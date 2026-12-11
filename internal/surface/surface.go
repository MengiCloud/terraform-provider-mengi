// Package surface describes what a provider offers its users (resources,
// data sources and configuration, with every attribute) and compares two
// releases' surfaces to choose the next semantic version.
package surface

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// format is the version of the JSON form Marshal writes. A surface in
// another form cannot be compared with this one.
const format = 1

// Need says whether a user can or must give a value (Field.Input), or can
// or always does get one back (Field.Output).
type Need string

const (
	None     Need = ""
	Optional Need = "optional"
	Required Need = "required"
)

// Field is one attribute, or one attribute nested in another, as users see
// it.
type Field struct {
	// Type is a scalar or collection type such as "string" or
	// "list(string)". A nested object is "object", or a collection of
	// them such as "list(object)", and its attributes are fields of their
	// own.
	Type   string `json:"type"`
	Input  Need   `json:"input,omitempty"`
	Output Need   `json:"output,omitempty"`
	// Sensitive: the value is sensitive. Terraform marks an attribute
	// once for both sides; Pulumi marks an input and an output secret
	// apart, so there Sensitive is the input's marking and
	// OutputSensitive the output's.
	Sensitive       bool `json:"sensitive,omitempty"`
	OutputSensitive bool `json:"output_sensitive,omitempty"`
	// Replaces: changing the value replaces the resource.
	Replaces bool `json:"replaces,omitempty"`
	// WriteOnly: Terraform keeps the value out of plans and state. Losing
	// it makes the value readable, secrets included, so a diff that changes
	// it is never additive.
	WriteOnly bool `json:"write_only,omitempty"`
}

// Surface maps each object of a provider, such as "resource mengi_secret"
// or "provider", to its fields by path: "volumes.size_gb" is size_gb in the
// nested object volumes.
type Surface struct {
	// Kind is the kind of provider: "terraform" or "pulumi".
	Kind    string                      `json:"kind"`
	Objects map[string]map[string]Field `json:"objects"`
}

// Marshal writes s as indented JSON, the form Load reads back.
func Marshal(s Surface) ([]byte, error) {
	raw, err := json.MarshalIndent(struct {
		Format int `json:"format"`
		Surface
	}{format, s}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// Load reads a surface that Marshal wrote, or a Pulumi package schema.
func Load(raw []byte) (Surface, error) {
	var head struct {
		Format int    `json:"format"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return Surface{}, err
	}
	switch {
	case head.Format == format:
		var s Surface
		if err := json.Unmarshal(raw, &s); err != nil {
			return Surface{}, err
		}
		// A cut-off file would otherwise read as one whose objects were
		// all removed.
		if s.Kind == "" || s.Objects == nil {
			return Surface{}, fmt.Errorf("a surface without its kind or objects")
		}
		return s, nil
	case head.Format != 0:
		return Surface{}, fmt.Errorf("surface format %d, want %d", head.Format, format)
	case head.Name != "":
		return FromPulumi(raw)
	}
	return Surface{}, fmt.Errorf("neither a provider surface nor a Pulumi package schema")
}

// Change is one difference between two surfaces.
type Change struct {
	Object string
	// Path is the field's, or empty for a change of the whole object.
	Path     string
	What     string
	Breaking bool
}

func (c Change) String() string {
	kind := "compatible"
	if c.Breaking {
		kind = "breaking"
	}
	where := c.Object
	if c.Path != "" {
		where += ": " + c.Path
	}
	return kind + ": " + where + ": " + c.What
}

// legacyWriteOnly marks fields a Terraform surface generated before write_only
// was recorded left unreadable as write-only, so comparing such a surface with
// one that records the flag is not a breaking change. Only Terraform: a Pulumi
// input-only property is not write-only, and gaining an output for it is fine.
func legacyWriteOnly(s Surface) Surface {
	if s.Kind != "terraform" {
		return s
	}
	objects := make(map[string]map[string]Field, len(s.Objects))
	for name, fields := range s.Objects {
		copied := make(map[string]Field, len(fields))
		for path, f := range fields {
			if f.Output == None {
				f.WriteOnly = true
			}
			copied[path] = f
		}
		objects[name] = copied
	}
	return Surface{Kind: s.Kind, Objects: objects}
}

// Diff lists every difference from old to new that a user can notice,
// ignoring descriptions.
func Diff(old, new Surface) ([]Change, error) {
	if old.Kind != new.Kind {
		return nil, fmt.Errorf("cannot compare a %s surface with a %s one", old.Kind, new.Kind)
	}
	old, new = legacyWriteOnly(old), legacyWriteOnly(new)
	var changes []Change
	for _, obj := range union(old.Objects, new.Objects) {
		o, inOld := old.Objects[obj]
		n, inNew := new.Objects[obj]
		switch {
		case !inNew:
			changes = append(changes, Change{Object: obj, What: "removed", Breaking: true})
		case !inOld:
			changes = append(changes, Change{Object: obj, What: "added"})
		default:
			changes = append(changes, diffObject(obj, o, n)...)
		}
	}
	return changes, nil
}

func diffObject(obj string, old, new map[string]Field) []Change {
	var changes []Change
	for _, path := range union(old, new) {
		o, inOld := old[path]
		n, inNew := new[path]
		switch {
		case !inNew:
			changes = append(changes, Change{obj, path, "removed", true})
		case !inOld:
			// A required field in a new nested object binds only those who
			// start using the object.
			parent, nested := parentOf(path)
			_, parentExisted := old[parent]
			if n.Input == Required && (!nested || parentExisted) {
				changes = append(changes, Change{obj, path, "added as a required argument", true})
			} else {
				changes = append(changes, Change{obj, path, "added", false})
			}
		default:
			for _, c := range compare(o, n) {
				changes = append(changes, Change{obj, path, c.what, c.breaking})
			}
		}
	}
	return changes
}

type difference struct {
	what     string
	breaking bool
}

// compare lists how a field changed. A change is breaking when a
// configuration or program that worked with old can fail, or do something
// else, with new.
func compare(o, n Field) []difference {
	var d []difference
	if o.Type != n.Type {
		d = append(d, difference{fmt.Sprintf("type changes from %s to %s", o.Type, n.Type), true})
	}
	switch {
	case o.Input == n.Input:
	case n.Input == Required:
		d = append(d, difference{"becomes required", true})
	case n.Input == None:
		d = append(d, difference{"can no longer be set", true})
	default:
		d = append(d, difference{fmt.Sprintf("input changes from %q to %q", o.Input, n.Input), false})
	}
	switch {
	case o.Output == n.Output:
	case n.Output == None:
		d = append(d, difference{"can no longer be read", true})
	case o.Output == None:
		d = append(d, difference{"can now be read", false})
	default:
		// Pulumi's Go and .NET SDKs type an output that may be unset
		// differently from one that is always set.
		d = append(d, difference{fmt.Sprintf("output changes from %q to %q", o.Output, n.Output), true})
	}
	if o.WriteOnly != n.WriteOnly {
		// Losing write-only makes a value that Terraform kept out of plans
		// and state readable, secrets included.
		d = append(d, difference{fmt.Sprintf("write-only changes from %t to %t", o.WriteOnly, n.WriteOnly), true})
	}
	if o.Sensitive != n.Sensitive {
		// Terraform refuses an output that shows a sensitive value unless
		// the output is marked sensitive too.
		d = append(d, difference{fmt.Sprintf("sensitive changes from %t to %t", o.Sensitive, n.Sensitive), n.Sensitive})
	}
	if o.OutputSensitive != n.OutputSensitive {
		d = append(d, difference{fmt.Sprintf("output sensitive changes from %t to %t", o.OutputSensitive, n.OutputSensitive), n.OutputSensitive})
	}
	if o.Replaces != n.Replaces {
		if n.Replaces {
			d = append(d, difference{"changing it now replaces the resource", true})
		} else {
			d = append(d, difference{"changing it no longer replaces the resource", false})
		}
	}
	return d
}

// parentOf returns the path of the object a nested field is in.
func parentOf(path string) (string, bool) {
	i := strings.LastIndexByte(path, '.')
	if i < 0 {
		return "", false
	}
	return path[:i], true
}

func union[V any](a, b map[string]V) []string {
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// Bump is the part of a version a release raises.
type Bump int

const (
	Patch Bump = iota
	Minor
	Major
)

func (b Bump) String() string {
	return [...]string{"patch", "minor", "major"}[b]
}

// BumpFor is the bump changes call for: major for a breaking change, minor
// for any other change, patch for none.
func BumpFor(changes []Change) Bump {
	b := Patch
	for _, c := range changes {
		if c.Breaking {
			return Major
		}
		b = Minor
	}
	return b
}

// Next is the version after last, a tag such as v1.4.2, for bump b. Before
// 1.0 the minor counts as the major: a breaking change raises the minor and
// any other change the patch, so that "~> 0.4.0" never takes a breaking
// change.
func Next(last string, b Bump) (string, error) {
	parts := strings.Split(strings.TrimPrefix(last, "v"), ".")
	if !strings.HasPrefix(last, "v") || len(parts) != 3 {
		return "", fmt.Errorf("last version %q: want vMAJOR.MINOR.PATCH", last)
	}
	var v [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || strconv.Itoa(n) != p {
			return "", fmt.Errorf("last version %q: want vMAJOR.MINOR.PATCH", last)
		}
		v[i] = n
	}
	if v[0] == 0 && b > Patch {
		b--
	}
	switch b {
	case Major:
		v = [3]int{v[0] + 1, 0, 0}
	case Minor:
		v = [3]int{v[0], v[1] + 1, 0}
	default:
		v[2]++
	}
	return fmt.Sprintf("v%d.%d.%d", v[0], v[1], v[2]), nil
}
