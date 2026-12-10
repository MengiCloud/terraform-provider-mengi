package surface

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// FromPulumi reads the surface of a Pulumi package from its schema, the one
// `pulumi package get-schema` prints. A Pulumi schema does not say which
// properties replace a resource: compare the surfaces of the Terraform
// provider a bridged package is built from for that.
func FromPulumi(raw []byte) (Surface, error) {
	var schema struct {
		Config struct {
			Variables map[string]pulumiProperty `json:"variables"`
			Required  []string                  `json:"required"`
		} `json:"config"`
		Provider  pulumiResource            `json:"provider"`
		Resources map[string]pulumiResource `json:"resources"`
		Functions map[string]struct {
			Inputs  *pulumiObject `json:"inputs"`
			Outputs *pulumiObject `json:"outputs"`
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
		var in, out pulumiObject
		if fn.Inputs != nil {
			in = *fn.Inputs
		}
		if fn.Outputs != nil {
			out = *fn.Outputs
		}
		add("function "+token, l.object(in, out))
	}
	return s, l.err
}

type pulumiProperty struct {
	Type                 string          `json:"type"`
	Ref                  string          `json:"$ref"`
	Items                *pulumiProperty `json:"items"`
	AdditionalProperties *pulumiProperty `json:"additionalProperties"`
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
	Type string            `json:"type"`
	Enum []json.RawMessage `json:"enum"`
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
	l.add(f, "", in, out, nil)
	return f
}

func (l *pulumiLoader) add(f map[string]Field, prefix string, in, out pulumiObject, seen []string) {
	for _, name := range union(in.Properties, out.Properties) {
		path := join(prefix, name)
		field := Field{Input: need(in, name), Output: need(out, name)}
		prop, ok := out.Properties[name]
		if !ok {
			prop = in.Properties[name]
		}
		typ, ref, err := l.typeOf(prop)
		if err != nil {
			l.fail(fmt.Errorf("%s: %w", path, err))
			return
		}
		field.Type = typ
		f[path] = field
		if ref == "" {
			continue
		}
		if slices.Contains(seen, ref) {
			l.fail(fmt.Errorf("%s: type %s contains itself", path, ref))
			return
		}
		nested := l.types[ref].pulumiObject
		var nestedIn, nestedOut pulumiObject
		if field.Input != None {
			nestedIn = nested
		}
		if field.Output != None {
			nestedOut = nested
		}
		l.add(f, path, nestedIn, nestedOut, append(seen, ref))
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
	switch {
	case p.Ref != "" && strings.HasPrefix(p.Ref, typeRef):
		token := strings.TrimPrefix(p.Ref, typeRef)
		t, ok := l.types[token]
		switch {
		case !ok:
			return "", "", fmt.Errorf("unknown type %s", token)
		case t.Enum != nil:
			values := make([]string, len(t.Enum))
			for i, v := range t.Enum {
				values[i] = string(v)
			}
			slices.Sort(values)
			return "enum(" + strings.Join(values, ", ") + ")", "", nil
		}
		return "object", token, nil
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
