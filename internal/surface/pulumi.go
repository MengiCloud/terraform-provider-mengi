package surface

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// FromPulumi reads the surface of a Pulumi package from its schema, the one
// `pulumi package get-schema` prints. A package bridged from a Terraform
// provider built with the plugin framework does not mark the properties that
// replace a resource (willReplaceOnChanges): compare the surfaces of that
// Terraform provider for them.
func FromPulumi(raw []byte) (Surface, error) {
	var schema struct {
		Config struct {
			Variables map[string]pulumiProperty `json:"variables"`
			// Pulumi writes the names of the required variables under
			// "defaults" (ConfigSpec.Required in pulumi/pkg/codegen/schema).
			Required []string `json:"defaults"`
		} `json:"config"`
		Provider  pulumiResource            `json:"provider"`
		Resources map[string]pulumiResource `json:"resources"`
		Functions map[string]struct {
			Inputs *pulumiObject `json:"inputs"`
			// An object type, or since Pulumi 3.x any type.
			Outputs json.RawMessage `json:"outputs"`
		} `json:"functions"`
		Types map[string]pulumiType `json:"types"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return Surface{}, err
	}
	l := pulumiLoader{types: schema.Types}
	s := Surface{Kind: "pulumi", Objects: map[string]map[string]Field{}}
	add := func(name string, f map[string]Field) {
		if l.err == nil {
			s.Objects[name] = f
		}
	}
	add("config", l.object(pulumiObject{schema.Config.Variables, schema.Config.Required}, pulumiObject{}))
	add("provider", l.resource(schema.Provider))
	for token, r := range schema.Resources {
		add("resource "+token, l.resource(r))
	}
	for token, fn := range schema.Functions {
		var in pulumiObject
		if fn.Inputs != nil {
			in = *fn.Inputs
		}
		out, err := functionOutputs(fn.Outputs)
		if err != nil {
			return Surface{}, fmt.Errorf("function %s: %w", token, err)
		}
		add("function "+token, l.object(in, out))
	}
	return s, l.err
}

// functionOutputs reads what a function returns: an object type's
// properties, or any other type as one property named "return".
func functionOutputs(raw json.RawMessage) (pulumiObject, error) {
	var obj pulumiObject
	if len(raw) == 0 || string(raw) == "null" {
		return obj, nil
	}
	if err := json.Unmarshal(raw, &obj); err != nil || obj.Properties != nil {
		return obj, err
	}
	var typ pulumiProperty
	if err := json.Unmarshal(raw, &typ); err != nil {
		return obj, err
	}
	if typ.Type == "" && typ.Ref == "" && typ.OneOf == nil {
		return pulumiObject{}, nil
	}
	return pulumiObject{map[string]pulumiProperty{"return": typ}, []string{"return"}}, nil
}

type pulumiProperty struct {
	Type                 string           `json:"type"`
	Ref                  string           `json:"$ref"`
	Items                *pulumiProperty  `json:"items"`
	AdditionalProperties *pulumiProperty  `json:"additionalProperties"`
	OneOf                []pulumiProperty `json:"oneOf"`
	// Plain values are not wrapped in Input or Output in the SDKs.
	Plain                bool `json:"plain"`
	Secret               bool `json:"secret"`
	ReplaceOnChanges     bool `json:"replaceOnChanges"`
	WillReplaceOnChanges bool `json:"willReplaceOnChanges"`
}

type pulumiObject struct {
	Properties map[string]pulumiProperty `json:"properties"`
	Required   []string                  `json:"required"`
}

type pulumiResource struct {
	Properties      map[string]pulumiProperty `json:"properties"`
	Required        []string                  `json:"required"`
	InputProperties map[string]pulumiProperty `json:"inputProperties"`
	RequiredInputs  []string                  `json:"requiredInputs"`
}

type pulumiType struct {
	pulumiObject
	Type string `json:"type"`
	// The SDKs name each value; its description does not count.
	Enum []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
	} `json:"enum"`
}

const typeRef = "#/types/"

type pulumiLoader struct {
	types map[string]pulumiType
	err   error
}

func (l *pulumiLoader) resource(r pulumiResource) map[string]Field {
	return l.object(pulumiObject{r.InputProperties, r.RequiredInputs}, pulumiObject{r.Properties, r.Required})
}

// object merges the inputs and outputs of a resource, function or object
// type into one set of fields.
func (l *pulumiLoader) object(in, out pulumiObject) map[string]Field {
	f := map[string]Field{}
	l.add(f, "", pulumiSide{obj: in}, pulumiSide{obj: out})
	return f
}

// pulumiSide is the inputs or the outputs of an object, with the object
// types it is nested in, to find a type that contains itself.
type pulumiSide struct {
	obj  pulumiObject
	seen []string
}

// add reads the property name from the inputs and the outputs on their own,
// so that a change to either side counts.
func (l *pulumiLoader) add(f map[string]Field, prefix string, in, out pulumiSide) {
	for _, name := range union(in.obj.Properties, out.obj.Properties) {
		path := join(prefix, name)
		field := Field{Input: need(in.obj, name), Output: need(out.obj, name)}
		var types []string
		var nestedIn, nestedOut pulumiSide
		for _, side := range []struct {
			pulumiSide
			nested *pulumiSide
			secret *bool
		}{{in, &nestedIn, &field.Sensitive}, {out, &nestedOut, &field.OutputSensitive}} {
			prop, ok := side.obj.Properties[name]
			if !ok {
				continue
			}
			typ, ref, err := l.typeOf(prop)
			if err != nil {
				l.fail(fmt.Errorf("%s: %w", path, err))
				return
			}
			types = append(types, typ)
			*side.secret = prop.Secret
			field.Replaces = field.Replaces || prop.ReplaceOnChanges || prop.WillReplaceOnChanges
			if ref == "" {
				continue
			}
			if slices.Contains(side.seen, ref) {
				l.fail(fmt.Errorf("%s: type %s contains itself", path, ref))
				return
			}
			*side.nested = pulumiSide{l.types[ref].pulumiObject, append(slices.Clip(side.seen), ref)}
		}
		field.Type = types[0]
		if len(types) == 2 && types[0] != types[1] {
			field.Type = "input " + types[0] + ", output " + types[1]
		}
		f[path] = field
		if nestedIn.obj.Properties != nil || nestedOut.obj.Properties != nil {
			l.add(f, path, nestedIn, nestedOut)
		}
	}
}

// need says whether obj takes or gives the property name, and whether it
// must.
func need(obj pulumiObject, name string) Need {
	switch {
	case obj.Properties == nil:
		return None
	case slices.Contains(obj.Required, name):
		return Required
	}
	if _, ok := obj.Properties[name]; ok {
		return Optional
	}
	return None
}

// typeOf names the type of p and, when it holds an object type, returns that
// type's token, whose properties become fields of their own.
func (l *pulumiLoader) typeOf(p pulumiProperty) (string, string, error) {
	typ, ref, err := l.baseTypeOf(p)
	if p.Plain {
		typ = "plain " + typ
	}
	return typ, ref, err
}

func (l *pulumiLoader) baseTypeOf(p pulumiProperty) (string, string, error) {
	switch {
	case p.OneOf != nil:
		alternatives := make([]string, len(p.OneOf))
		for i, alt := range p.OneOf {
			typ, ref, err := l.typeOf(alt)
			if err != nil {
				return "", "", err
			}
			if ref != "" {
				return "", "", fmt.Errorf("a union of object types, which the comparison does not support")
			}
			alternatives[i] = typ
		}
		return strings.TrimSpace(p.Type + " oneOf(" + strings.Join(alternatives, " | ") + ")"), "", nil
	case p.Ref != "" && strings.HasPrefix(p.Ref, typeRef):
		// Pulumi escapes the token in a reference, not in its key.
		token, err := url.PathUnescape(strings.TrimPrefix(p.Ref, typeRef))
		if err != nil {
			return "", "", fmt.Errorf("reference %s: %w", p.Ref, err)
		}
		t, ok := l.types[token]
		switch {
		case !ok:
			return "", "", fmt.Errorf("unknown type %s", token)
		case t.Enum != nil:
			values := make([]string, len(t.Enum))
			for i, v := range t.Enum {
				values[i] = string(v.Value)
				if v.Name != "" {
					values[i] = v.Name + "=" + values[i]
				}
			}
			slices.Sort(values)
			// The SDKs name the enum after the token.
			return "enum " + token + " " + t.Type + "(" + strings.Join(values, ", ") + ")", "", nil
		}
		// The SDKs name a class after the token.
		return "object " + token, token, nil
	case p.Ref != "":
		return p.Ref, "", nil
	case p.Type == "array" && p.Items != nil:
		elem, ref, err := l.typeOf(*p.Items)
		return "array(" + elem + ")", ref, err
	case p.Type == "object" && p.AdditionalProperties != nil:
		elem, ref, err := l.typeOf(*p.AdditionalProperties)
		return "map(" + elem + ")", ref, err
	case p.Type != "":
		return p.Type, "", nil
	}
	return "", "", fmt.Errorf("a property with neither a type nor a $ref")
}

func (l *pulumiLoader) fail(err error) {
	if l.err == nil {
		l.err = err
	}
}
