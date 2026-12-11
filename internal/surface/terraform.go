package surface

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// FromProvider reads the surface of a Terraform provider from the schema it
// serves Terraform, the one `terraform providers schema -json` prints. That
// schema does not say which attributes replace a resource when they change,
// so FromProvider plans a change of each argument and records what the plan
// replaces.
func FromProvider(ctx context.Context, p provider.Provider) (Surface, error) {
	server, err := providerserver.NewProtocol6WithError(p)()
	if err != nil {
		return Surface{}, err
	}
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		return Surface{}, err
	}
	if err := diagnosticsError(schemas.Diagnostics); err != nil {
		return Surface{}, err
	}
	// A kind of object this package cannot describe must not slip through
	// a release unnoticed.
	if n := len(schemas.Functions) + len(schemas.ListResourceSchemas) + len(schemas.ActionSchemas) +
		len(schemas.StateStoreSchemas); n > 0 {
		return Surface{}, fmt.Errorf("the provider has functions, list resources, actions or state stores, " +
			"which surface does not describe yet")
	}
	s := Surface{Kind: "terraform", Objects: map[string]map[string]Field{}}
	s.Objects["provider"] = fields(schemas.Provider.Block)
	for name, schema := range schemas.DataSourceSchemas {
		s.Objects["data source "+name] = fields(schema.Block)
	}
	for name, schema := range schemas.EphemeralResourceSchemas {
		s.Objects["ephemeral resource "+name] = fields(schema.Block)
	}
	for name, schema := range schemas.ResourceSchemas {
		f := fields(schema.Block)
		replacing, err := replacements(ctx, server, name, schema, f)
		if err != nil {
			return Surface{}, fmt.Errorf("resource %s: %w", name, err)
		}
		for _, path := range replacing {
			field, ok := f[path]
			if !ok {
				return Surface{}, fmt.Errorf("resource %s: a plan replaces it for %s, which is not in its schema",
					name, path)
			}
			field.Replaces = true
			f[path] = field
		}
		s.Objects["resource "+name] = f
	}
	return s, nil
}

func fields(b *tfprotov6.SchemaBlock) map[string]Field {
	f := map[string]Field{}
	addBlock(f, "", b)
	return f
}

func addBlock(f map[string]Field, prefix string, b *tfprotov6.SchemaBlock) {
	addAttributes(f, prefix, b.Attributes)
	for _, nb := range b.BlockTypes {
		path := join(prefix, nb.TypeName)
		in := Optional
		if nb.MinItems > 0 {
			in = Required
		}
		f[path] = Field{Type: blockType(nb.Nesting), Input: in, Output: Optional}
		addBlock(f, path, nb.Block)
	}
}

func addAttributes(f map[string]Field, prefix string, attributes []*tfprotov6.SchemaAttribute) {
	for _, a := range attributes {
		path := join(prefix, a.Name)
		field := Field{Input: input(a), Output: Optional, Sensitive: a.Sensitive, WriteOnly: a.WriteOnly}
		if a.WriteOnly {
			field.Output = None
		}
		if a.NestedType != nil {
			field.Type = objectType(a.NestedType.Nesting)
			addAttributes(f, path, a.NestedType.Attributes)
		} else {
			field.Type = typeName(a.Type)
		}
		f[path] = field
	}
}

func input(a *tfprotov6.SchemaAttribute) Need {
	switch {
	case a.Required:
		return Required
	case a.Optional:
		return Optional
	}
	return None
}

func objectType(n tfprotov6.SchemaObjectNestingMode) string {
	switch n {
	case tfprotov6.SchemaObjectNestingModeList:
		return "list(object)"
	case tfprotov6.SchemaObjectNestingModeSet:
		return "set(object)"
	case tfprotov6.SchemaObjectNestingModeMap:
		return "map(object)"
	}
	return "object"
}

func blockType(n tfprotov6.SchemaNestedBlockNestingMode) string {
	switch n {
	case tfprotov6.SchemaNestedBlockNestingModeList:
		return "list(block)"
	case tfprotov6.SchemaNestedBlockNestingModeSet:
		return "set(block)"
	case tfprotov6.SchemaNestedBlockNestingModeMap:
		return "map(block)"
	}
	return "block"
}

// typeName writes t in Terraform's type constraint syntax.
func typeName(t tftypes.Type) string {
	switch t := t.(type) {
	case tftypes.List:
		return "list(" + typeName(t.ElementType) + ")"
	case tftypes.Set:
		return "set(" + typeName(t.ElementType) + ")"
	case tftypes.Map:
		return "map(" + typeName(t.ElementType) + ")"
	case tftypes.Tuple:
		elems := make([]string, len(t.ElementTypes))
		for i, e := range t.ElementTypes {
			elems[i] = typeName(e)
		}
		return "tuple([" + strings.Join(elems, ", ") + "])"
	case tftypes.Object:
		attrs := make([]string, 0, len(t.AttributeTypes))
		for name, at := range t.AttributeTypes {
			if _, ok := t.OptionalAttributes[name]; ok {
				attrs = append(attrs, name+"=optional("+typeName(at)+")")
			} else {
				attrs = append(attrs, name+"="+typeName(at))
			}
		}
		slices.Sort(attrs)
		return "object({" + strings.Join(attrs, ", ") + "})"
	}
	switch {
	case t.Equal(tftypes.String):
		return "string"
	case t.Equal(tftypes.Number):
		return "number"
	case t.Equal(tftypes.Bool):
		return "bool"
	case t.Equal(tftypes.DynamicPseudoType):
		return "dynamic"
	}
	return t.String()
}

func join(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

// replacements plans, for each argument of a resource, an update that
// changes only that argument, and returns the paths the plans name as
// requiring replacement. A replacement that only some values trigger
// counts if changing a sample value does.
func replacements(ctx context.Context, server tfprotov6.ProviderServer, name string, schema *tfprotov6.Schema,
	f map[string]Field) ([]string, error) {
	typ := schema.ValueType()
	prior, err := tfprotov6.NewDynamicValue(typ, sample{}.block(schema.Block, ""))
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for path, field := range f {
		// A write-only argument is never in the state to compare with.
		if field.Input == None || field.Output == None {
			continue
		}
		proposed, err := tfprotov6.NewDynamicValue(typ, sample{change: path}.block(schema.Block, ""))
		if err != nil {
			return nil, err
		}
		config, err := tfprotov6.NewDynamicValue(typ, sample{change: path, config: true}.block(schema.Block, ""))
		if err != nil {
			return nil, err
		}
		resp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
			TypeName:         name,
			PriorState:       &prior,
			ProposedNewState: &proposed,
			Config:           &config,
		})
		if err != nil {
			return nil, err
		}
		if err := diagnosticsError(resp.Diagnostics); err != nil {
			return nil, fmt.Errorf("planning a change of %s: %w", path, err)
		}
		for _, p := range resp.RequiresReplace {
			found[attributeNames(p)] = true
		}
	}
	paths := make([]string, 0, len(found))
	for p := range found {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths, nil
}

// attributeNames drops the list indexes, map keys and set values from p:
// environment_variables[0].name is environment_variables.name.
func attributeNames(p *tftypes.AttributePath) string {
	var names []string
	for _, step := range p.Steps() {
		if n, ok := step.(tftypes.AttributeName); ok {
			names = append(names, string(n))
		}
	}
	return strings.Join(names, ".")
}

// sample builds a resource value with every attribute set and every
// collection holding one element. Each primitive at or below the path
// change gets another value. With config, attributes a user cannot set are
// null, as in a configuration.
type sample struct {
	change string
	config bool
}

func (s sample) block(b *tfprotov6.SchemaBlock, prefix string) tftypes.Value {
	vals := s.attributes(b.Attributes, prefix)
	for _, nb := range b.BlockTypes {
		path := join(prefix, nb.TypeName)
		vals[nb.TypeName] = s.collection(nb.ValueType(), s.block(nb.Block, path))
	}
	return tftypes.NewValue(b.ValueType(), vals)
}

func (s sample) attributes(attributes []*tfprotov6.SchemaAttribute, prefix string) map[string]tftypes.Value {
	vals := map[string]tftypes.Value{}
	for _, a := range attributes {
		path := join(prefix, a.Name)
		switch {
		case a.WriteOnly || (s.config && input(a) == None):
			vals[a.Name] = tftypes.NewValue(a.ValueType(), nil)
		case a.NestedType != nil:
			objType := a.NestedType.ValueType()
			vals[a.Name] = s.collection(objType, tftypes.NewValue(elementType(objType),
				s.attributes(a.NestedType.Attributes, path)))
		default:
			vals[a.Name] = primitiveSample(a.ValueType(), s.changes(path))
		}
	}
	return vals
}

// changes reports whether the value at path gets the other sample value.
func (s sample) changes(path string) bool {
	return s.change != "" && (path == s.change || strings.HasPrefix(path, s.change+"."))
}

// collection wraps one object in a value of t: the object itself, or a
// list, set or map holding it.
func (s sample) collection(t tftypes.Type, obj tftypes.Value) tftypes.Value {
	switch t := t.(type) {
	case tftypes.List:
		return tftypes.NewValue(t, []tftypes.Value{obj})
	case tftypes.Set:
		return tftypes.NewValue(t, []tftypes.Value{obj})
	case tftypes.Map:
		return tftypes.NewValue(t, map[string]tftypes.Value{"k": obj})
	}
	return obj
}

func elementType(t tftypes.Type) tftypes.Type {
	switch t := t.(type) {
	case tftypes.List:
		return t.ElementType
	case tftypes.Set:
		return t.ElementType
	case tftypes.Map:
		return t.ElementType
	}
	return t
}

func primitiveSample(t tftypes.Type, other bool) tftypes.Value {
	switch t := t.(type) {
	case tftypes.List:
		return tftypes.NewValue(t, []tftypes.Value{primitiveSample(t.ElementType, other)})
	case tftypes.Set:
		return tftypes.NewValue(t, []tftypes.Value{primitiveSample(t.ElementType, other)})
	case tftypes.Map:
		return tftypes.NewValue(t, map[string]tftypes.Value{"k": primitiveSample(t.ElementType, other)})
	case tftypes.Tuple:
		elems := make([]tftypes.Value, len(t.ElementTypes))
		for i, e := range t.ElementTypes {
			elems[i] = primitiveSample(e, other)
		}
		return tftypes.NewValue(t, elems)
	case tftypes.Object:
		attrs := map[string]tftypes.Value{}
		for name, at := range t.AttributeTypes {
			attrs[name] = primitiveSample(at, other)
		}
		return tftypes.NewValue(t, attrs)
	}
	switch {
	case t.Equal(tftypes.Number):
		if other {
			return tftypes.NewValue(t, big.NewFloat(2))
		}
		return tftypes.NewValue(t, big.NewFloat(1))
	case t.Equal(tftypes.Bool):
		return tftypes.NewValue(t, other)
	case t.Equal(tftypes.DynamicPseudoType):
		return primitiveSample(tftypes.String, other)
	}
	if other {
		return tftypes.NewValue(tftypes.String, "b")
	}
	return tftypes.NewValue(tftypes.String, "a")
}

func diagnosticsError(diags []*tfprotov6.Diagnostic) error {
	var errs []string
	for _, d := range diags {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			errs = append(errs, d.Summary+": "+d.Detail)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%s", strings.Join(errs, "; "))
}
