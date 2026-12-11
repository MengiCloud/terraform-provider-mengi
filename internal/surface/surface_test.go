package surface

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

// fixture reads a schema from testdata as generic JSON, for a test to change.
func fixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func load(t *testing.T, v map[string]any) Surface {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// at follows keys through nested JSON objects.
func at(v any, keys ...string) map[string]any {
	for _, k := range keys {
		v = v.(map[string]any)[k]
	}
	return v.(map[string]any)
}

type diffCase struct {
	name   string
	change func(schema map[string]any)
	want   Bump
	// A line the change list must hold.
	wantChange string
}

func runDiffCases(t *testing.T, file string, cases []diffCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := load(t, fixture(t, file))
			changed := fixture(t, file)
			tc.change(changed)
			changes, err := Diff(old, load(t, changed))
			if err != nil {
				t.Fatal(err)
			}
			lines := make([]string, len(changes))
			for i, c := range changes {
				lines[i] = c.String()
			}
			if got := BumpFor(changes); got != tc.want {
				t.Errorf("bump %s, want %s; changes: %q", got, tc.want, lines)
			}
			if tc.wantChange != "" && !slices.Contains(lines, tc.wantChange) {
				t.Errorf("changes %q lack %q", lines, tc.wantChange)
			}
		})
	}
}

func TestDiffTerraform(t *testing.T) {
	field := func(s map[string]any, obj, path string) map[string]any { return at(s, "objects", obj, path) }
	runDiffCases(t, "terraform.json", []diffCase{
		{"nothing", func(map[string]any) {}, Patch, ""},
		{"resource removed", func(s map[string]any) {
			delete(at(s, "objects"), "resource mengi_secret")
		}, Major, "breaking: resource mengi_secret: removed"},
		{"data source added", func(s map[string]any) {
			at(s, "objects")["data source mengi_secret"] = map[string]any{
				"name": map[string]any{"type": "string", "input": "required", "output": "optional"}}
		}, Minor, "compatible: data source mengi_secret: added"},
		{"attribute removed", func(s map[string]any) {
			delete(at(s, "objects", "resource mengi_deployment"), "replicas")
		}, Major, "breaking: resource mengi_deployment: replicas: removed"},
		{"attribute renamed", func(s map[string]any) {
			r := at(s, "objects", "resource mengi_secret")
			r["org_id"] = r["organization_id"]
			delete(r, "organization_id")
		}, Major, "breaking: resource mengi_secret: organization_id: removed"},
		{"nested attribute removed", func(s map[string]any) {
			delete(at(s, "objects", "resource mengi_deployment"), "environment_variables.secret_ref")
		}, Major, "breaking: resource mengi_deployment: environment_variables.secret_ref: removed"},
		{"optional attribute added", func(s map[string]any) {
			at(s, "objects", "resource mengi_deployment")["image_pull_policy"] = map[string]any{
				"type": "string", "input": "optional", "output": "optional"}
		}, Minor, "compatible: resource mengi_deployment: image_pull_policy: added"},
		{"required attribute added", func(s map[string]any) {
			at(s, "objects", "resource mengi_deployment")["region"] = map[string]any{
				"type": "string", "input": "required", "output": "optional"}
		}, Major, "breaking: resource mengi_deployment: region: added as a required argument"},
		{"required attribute added to an existing nested object", func(s map[string]any) {
			at(s, "objects", "resource mengi_deployment")["environment_variables.scope"] = map[string]any{
				"type": "string", "input": "required", "output": "optional"}
		}, Major, "breaking: resource mengi_deployment: environment_variables.scope: added as a required argument"},
		{"new nested object with a required attribute", func(s map[string]any) {
			r := at(s, "objects", "resource mengi_deployment")
			r["sidecars"] = map[string]any{"type": "list(object)", "input": "optional", "output": "optional"}
			r["sidecars.image"] = map[string]any{"type": "string", "input": "required", "output": "optional"}
		}, Minor, "compatible: resource mengi_deployment: sidecars.image: added"},
		{"type changes", func(s map[string]any) {
			field(s, "resource mengi_deployment", "replicas")["type"] = "string"
		}, Major, "breaking: resource mengi_deployment: replicas: type changes from number to string"},
		{"optional becomes required", func(s map[string]any) {
			field(s, "resource mengi_deployment", "replicas")["input"] = "required"
		}, Major, "breaking: resource mengi_deployment: replicas: becomes required"},
		{"required becomes optional", func(s map[string]any) {
			field(s, "resource mengi_deployment", "name")["input"] = "optional"
		}, Minor, `compatible: resource mengi_deployment: name: input changes from "required" to "optional"`},
		{"argument becomes computed only", func(s map[string]any) {
			delete(field(s, "resource mengi_deployment", "replicas"), "input")
		}, Major, "breaking: resource mengi_deployment: replicas: can no longer be set"},
		{"changing it starts replacing the resource", func(s map[string]any) {
			field(s, "resource mengi_deployment", "replicas")["replaces"] = true
		}, Major, "breaking: resource mengi_deployment: replicas: changing it now replaces the resource"},
		{"changing it stops replacing the resource", func(s map[string]any) {
			delete(field(s, "resource mengi_deployment", "cluster_id"), "replaces")
		}, Minor, "compatible: resource mengi_deployment: cluster_id: changing it no longer replaces the resource"},
		{"attribute becomes sensitive", func(s map[string]any) {
			field(s, "resource mengi_secret", "key")["sensitive"] = true
		}, Major, "breaking: resource mengi_secret: key: sensitive changes from false to true"},
		{"attribute stops being sensitive", func(s map[string]any) {
			delete(field(s, "resource mengi_secret", "value"), "sensitive")
		}, Minor, "compatible: resource mengi_secret: value: sensitive changes from true to false"},
	})
}

func TestDiffPulumi(t *testing.T) {
	const deployment, envType = "mengi:index/deployment:Deployment",
		"mengi:index/DeploymentEnvironmentVariable:DeploymentEnvironmentVariable"
	resource := func(s map[string]any) map[string]any { return at(s, "resources", deployment) }
	runDiffCases(t, "pulumi.json", []diffCase{
		{"nothing", func(map[string]any) {}, Patch, ""},
		{"descriptions only", func(s map[string]any) {
			s["description"] = "Another description."
			at(resource(s), "inputProperties", "name")["description"] = "Another description."
		}, Patch, ""},
		{"input removed", func(s map[string]any) {
			delete(at(resource(s), "inputProperties"), "replicas")
		}, Major, "breaking: resource " + deployment + ": replicas: can no longer be set"},
		{"output removed", func(s map[string]any) {
			delete(at(resource(s), "properties"), "status")
		}, Major, "breaking: resource " + deployment + ": status: removed"},
		{"output may be unset", func(s map[string]any) {
			r := resource(s)
			r["required"] = slices.DeleteFunc(r["required"].([]any), func(v any) bool { return v == "status" })
		}, Major, "breaking: resource " + deployment + `: status: output changes from "required" to "optional"`},
		{"input becomes required", func(s map[string]any) {
			r := resource(s)
			r["requiredInputs"] = append(r["requiredInputs"].([]any), "replicas")
		}, Major, "breaking: resource " + deployment + ": replicas: becomes required"},
		{"optional input added", func(s map[string]any) {
			for _, k := range []string{"inputProperties", "properties"} {
				at(resource(s), k)["imagePullPolicy"] = map[string]any{"type": "string"}
			}
		}, Minor, "compatible: resource " + deployment + ": imagePullPolicy: added"},
		{"nested type's property changes type", func(s map[string]any) {
			at(s, "types", envType, "properties", "value")["type"] = "integer"
		}, Major, "breaking: resource " + deployment + ": environmentVariables.value: type changes from string to integer"},
		{"nested type renamed", func(s map[string]any) {
			const renamed = "mengi:index/DeploymentEnv:DeploymentEnv"
			types := at(s, "types")
			types[renamed] = types[envType]
			delete(types, envType)
			for _, k := range []string{"inputProperties", "properties"} {
				at(resource(s), k, "environmentVariables", "items")["$ref"] = "#/types/" + renamed
			}
		}, Major, "breaking: resource " + deployment + ": environmentVariables: type changes from array(object " +
			envType + ") to array(object mengi:index/DeploymentEnv:DeploymentEnv)"},
		{"nested type gains a required property", func(s map[string]any) {
			t := at(s, "types", envType)
			at(t, "properties")["scope"] = map[string]any{"type": "string"}
			t["required"] = append(t["required"].([]any), "scope")
		}, Major, "breaking: resource " + deployment + ": environmentVariables.scope: added as a required argument"},
		{"function added", func(s map[string]any) {
			at(s, "functions")["mengi:index/getSecret:getSecret"] = map[string]any{
				"outputs": map[string]any{"properties": map[string]any{"key": map[string]any{"type": "string"}}}}
		}, Minor, "compatible: function mengi:index/getSecret:getSecret: added"},
		{"function output removed", func(s map[string]any) {
			delete(at(s, "functions", "mengi:index/getCluster:getCluster", "outputs", "properties"), "region")
		}, Major, "breaking: function mengi:index/getCluster:getCluster: region: removed"},
		{"config variable removed", func(s map[string]any) {
			delete(at(s, "config", "variables"), "apiUrl")
		}, Major, "breaking: config: apiUrl: removed"},
		// Pulumi lists the required variables under "defaults".
		{"config variable becomes required", func(s map[string]any) {
			at(s, "config")["defaults"] = []any{"apiUrl"}
		}, Major, "breaking: config: apiUrl: becomes required"},
		{"input changes type, output does not", func(s map[string]any) {
			at(resource(s), "inputProperties", "replicas")["type"] = "string"
		}, Major, "breaking: resource " + deployment +
			": replicas: type changes from integer to input string, output integer"},
		{"input becomes secret", func(s map[string]any) {
			at(resource(s), "inputProperties", "name")["secret"] = true
		}, Major, "breaking: resource " + deployment + ": name: sensitive changes from false to true"},
		{"output stops being secret, input stays secret", func(s map[string]any) {
			delete(at(s, "provider", "properties", "apiKey"), "secret")
		}, Minor, "compatible: provider: apiKey: output sensitive changes from true to false"},
		{"input stops being secret, output stays secret", func(s map[string]any) {
			delete(at(s, "provider", "inputProperties", "apiKey"), "secret")
		}, Minor, "compatible: provider: apiKey: sensitive changes from true to false"},
		{"changing an input starts replacing the resource", func(s map[string]any) {
			at(resource(s), "inputProperties", "replicas")["willReplaceOnChanges"] = true
		}, Major, "breaking: resource " + deployment + ": replicas: changing it now replaces the resource"},
		{"input becomes plain", func(s map[string]any) {
			at(resource(s), "inputProperties", "replicas")["plain"] = true
		}, Major, "breaking: resource " + deployment +
			": replicas: type changes from integer to input plain integer, output integer"},
	})
}

// Shapes of a Pulumi schema that the fixture, bridged from Terraform, does
// not have.
func TestDiffPulumiShapes(t *testing.T) {
	type shape struct{ output, size, enum, mode string }
	schema := func(s shape) Surface {
		t.Helper()
		raw := fmt.Sprintf(`{"name": "x",
			"resources": {"x:index:R": {
				"inputProperties": {"mode": {"$ref": "#/types/%[4]s"}, "size": %[1]s},
				"properties": {"size": %[1]s}}},
			"functions": {"x:index:f": {"outputs": %[2]s}},
			"types": {"%[5]s": {"type": "string", "enum": %[3]s}}}`,
			s.size, s.output, s.enum, url.PathEscape(s.mode), s.mode)
		surface, err := FromPulumi([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return surface
	}
	base := shape{
		output: `{"type": "string"}`,
		size:   `{"type": "integer"}`,
		enum:   `[{"name": "Fast", "value": "fast", "description": "Fast."}]`,
		// Escaped in the reference, as Pulumi writes it.
		mode: "x:index/mode:Mode",
	}
	for _, tc := range []struct {
		name string
		edit func(*shape)
		// The change list, "" for none.
		want string
	}{
		{"enum value's description", func(s *shape) {
			s.enum = `[{"name": "Fast", "value": "fast", "description": "Quick."}]`
		}, ""},
		{"enum value renamed", func(s *shape) {
			s.enum = `[{"name": "Quick", "value": "fast"}]`
		}, `breaking: resource x:index:R: mode: type changes from enum x:index/mode:Mode string(Fast="fast") ` +
			`to enum x:index/mode:Mode string(Quick="fast")`},
		{"enum renamed", func(s *shape) {
			s.mode = "x:index/speed:Speed"
		}, `breaking: resource x:index:R: mode: type changes from enum x:index/mode:Mode string(Fast="fast") ` +
			`to enum x:index/speed:Speed string(Fast="fast")`},
		{"function returns another type", func(s *shape) {
			s.output = `{"type": "integer"}`
		}, "breaking: function x:index:f: return: type changes from string to integer"},
		{"union gains an alternative", func(s *shape) {
			s.size = `{"type": "integer", "oneOf": [{"type": "integer"}, {"type": "string"}]}`
		}, "breaking: resource x:index:R: size: type changes from integer to integer oneOf(integer | string)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := base
			tc.edit(&changed)
			changes, err := Diff(schema(base), schema(changed))
			if err != nil {
				t.Fatal(err)
			}
			lines := make([]string, len(changes))
			for i, c := range changes {
				lines[i] = c.String()
			}
			if got := strings.Join(lines, "\n"); got != tc.want {
				t.Errorf("changes:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

// A type nested in itself is refused; an input and an output of different
// object types, one of which holds the other, are not.
func TestFromPulumiNestedTypes(t *testing.T) {
	schema := func(aHolds string) string {
		return `{"name": "x",
			"resources": {"x:index:R": {
				"inputProperties": {"p": {"$ref": "#/types/x:index:A"}},
				"properties": {"p": {"$ref": "#/types/x:index:B"}}}},
			"types": {
				"x:index:A": {"type": "object", "properties": {"q": {"$ref": "#/types/x:index:` + aHolds + `"}}},
				"x:index:B": {"type": "object", "properties": {"r": {"type": "string"}}}}}`
	}
	s, err := FromPulumi([]byte(schema("B")))
	if err != nil {
		t.Fatal(err)
	}
	if f := s.Objects["resource x:index:R"]["p.q.r"]; f.Input != Optional {
		t.Errorf("p.q.r = %+v, want an optional input", f)
	}
	if _, err := FromPulumi([]byte(schema("A"))); err == nil || !strings.Contains(err.Error(), "contains itself") {
		t.Errorf("a type nested in itself: %v, want it refused", err)
	}
}

func TestFromPulumiRefusesUnionsOfObjects(t *testing.T) {
	_, err := FromPulumi([]byte(`{"name": "x",
		"resources": {"x:index:R": {"properties": {"p": {"oneOf": [{"$ref": "#/types/x:index:O"}, {"type": "string"}]}}}},
		"types": {"x:index:O": {"type": "object", "properties": {"q": {"type": "string"}}}}}`))
	if err == nil {
		t.Fatal("read a union of object types")
	}
}

func TestDiffRefusesToCompareDifferentKinds(t *testing.T) {
	_, err := Diff(load(t, fixture(t, "terraform.json")), load(t, fixture(t, "pulumi.json")))
	if err == nil {
		t.Fatal("compared a Terraform surface with a Pulumi one")
	}
}

func TestMarshalRoundTrips(t *testing.T) {
	s := load(t, fixture(t, "terraform.json"))
	raw, err := Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	if changes, _ := Diff(s, back); len(changes) > 0 || len(back.Objects) != len(s.Objects) {
		t.Errorf("read back with changes %v", changes)
	}
}

func TestLoadRefusesAnotherFormat(t *testing.T) {
	for _, raw := range []string{`{"format": 2, "kind": "terraform", "objects": {}}`, `{"objects": {}}`} {
		if _, err := Load([]byte(raw)); err == nil {
			t.Errorf("loaded %s", raw)
		}
	}
}

func TestNext(t *testing.T) {
	for _, tc := range []struct {
		last string
		bump Bump
		want string
	}{
		{"v1.4.2", Major, "v2.0.0"},
		{"v1.4.2", Minor, "v1.5.0"},
		{"v1.4.2", Patch, "v1.4.3"},
		// Before 1.0 a breaking change raises the minor, anything else the
		// patch.
		{"v0.4.2", Major, "v0.5.0"},
		{"v0.4.2", Minor, "v0.4.3"},
		{"v0.4.2", Patch, "v0.4.3"},
	} {
		if got, err := Next(tc.last, tc.bump); err != nil || got != tc.want {
			t.Errorf("Next(%s, %s) = %s, %v; want %s", tc.last, tc.bump, got, err, tc.want)
		}
	}
	for _, bad := range []string{"1.4.2", "v1.4", "v1.4.2-rc.1", "v01.4.2", "v1.-4.2", ""} {
		if got, err := Next(bad, Patch); err == nil {
			t.Errorf("Next(%q) = %s, want an error", bad, got)
		}
	}
}
