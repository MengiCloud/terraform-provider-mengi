package surface

import (
	"slices"
	"testing"
)

func TestAdditive(t *testing.T) {
	cases := []struct {
		name    string
		changes []Change
		want    bool
	}{
		{"no change", nil, true},
		{"a new resource", []Change{{Object: "resource mengi_thing", What: "added"}}, true},
		{"a new optional argument", []Change{{Object: "resource mengi_secret", Path: "note", What: "added"}}, true},
		{"a new readable output", []Change{{Object: "resource mengi_secret", Path: "fingerprint", What: "can now be read"}}, true},
		{"a removed field", []Change{{Object: "resource mengi_secret", Path: "value", What: "removed", Breaking: true}}, false},
		{"a removed resource", []Change{{Object: "resource mengi_secret", What: "removed", Breaking: true}}, false},
		{"a retyped field", []Change{{Object: "resource mengi_secret", Path: "value", What: "type changes from string to list(string)", Breaking: true}}, false},
		{"a new required argument", []Change{{Object: "resource mengi_secret", Path: "note", What: "added as a required argument", Breaking: true}}, false},
		{"an argument that becomes optional", []Change{{Object: "resource mengi_secret", Path: "name", What: `input changes from "required" to "optional"`}}, false},
		{"an argument that stops replacing", []Change{{Object: "resource mengi_secret", Path: "name", What: "changing it no longer replaces the resource"}}, false},
		{"a write-only argument becomes readable", []Change{{Object: "resource mengi_secret", Path: "value_wo", What: "write-only changes from true to false", Breaking: true}}, false},
		{"additive and breaking", []Change{
			{Object: "resource mengi_thing", What: "added"},
			{Object: "resource mengi_secret", Path: "value", What: "removed", Breaking: true},
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Additive(tc.changes); got != tc.want {
				t.Errorf("Additive(%v) = %t, want %t", tc.changes, got, tc.want)
			}
		})
	}
}

// A legacy surface (generated before write_only was recorded) marks a
// write-only attribute only by its absent output; the new flag alone must
// not make the diff breaking.
func TestLegacyWriteOnlyFlagIsNotBreaking(t *testing.T) {
	old := Surface{Kind: "terraform", Objects: map[string]map[string]Field{
		"resource mengi_secret": {"value_wo": {Type: "string", Input: Optional, Sensitive: true}},
	}}
	new := Surface{Kind: "terraform", Objects: map[string]map[string]Field{
		"resource mengi_secret": {"value_wo": {Type: "string", Input: Optional, Sensitive: true, WriteOnly: true}},
	}}
	changes, err := Diff(old, new)
	if err != nil {
		t.Fatal(err)
	}
	if !Additive(changes) {
		t.Errorf("recording write-only on a legacy field is breaking: %q", changes)
	}
	// Losing it — the field becomes readable — is still breaking.
	readable := Surface{Kind: "terraform", Objects: map[string]map[string]Field{
		"resource mengi_secret": {"value_wo": {Type: "string", Input: Optional, Output: Optional, Sensitive: true}},
	}}
	changes, err = Diff(new, readable)
	if err != nil {
		t.Fatal(err)
	}
	if Additive(changes) {
		t.Errorf("losing write-only is additive: %q", changes)
	}

	// The legacy inference is Terraform-only: a Pulumi input-only property
	// gaining an output is not write-only loss.
	pOld := Surface{Kind: "pulumi", Objects: map[string]map[string]Field{
		"function mengi:thing:query": {"query": {Type: "string", Input: Required}},
	}}
	pNew := Surface{Kind: "pulumi", Objects: map[string]map[string]Field{
		"function mengi:thing:query": {"query": {Type: "string", Input: Required, Output: Optional}},
	}}
	changes, err = Diff(pOld, pNew)
	if err != nil {
		t.Fatal(err)
	}
	if !Additive(changes) {
		t.Errorf("a Pulumi input gaining an output is breaking: %q", changes)
	}
}

// TestDiffAdditive runs each fixture through Diff, so a change of the What
// wording in Diff or compare fails here instead of reaching a workflow.
func TestDiffAdditive(t *testing.T) {
	const deployment = "mengi:index/deployment:Deployment"
	cases := map[string][]struct {
		name     string
		change   func(schema map[string]any)
		additive bool
	}{
		"terraform.json": {
			{"a new resource", func(s map[string]any) {
				s["objects"].(map[string]any)["resource mengi_thing"] = map[string]any{
					"name": map[string]any{"type": "string", "input": "required", "output": "optional"},
				}
			}, true},
			{"a new optional argument", func(s map[string]any) {
				at(s, "objects", "resource mengi_secret")["note"] = map[string]any{"type": "string", "input": "optional", "output": "optional"}
			}, true},
			{"a new output", func(s map[string]any) {
				at(s, "objects", "resource mengi_secret")["fingerprint"] = map[string]any{"type": "string", "output": "optional"}
			}, true},
			{"a removed argument", func(s map[string]any) {
				delete(at(s, "objects", "resource mengi_secret"), "organization_id")
			}, false},
			{"a new required argument", func(s map[string]any) {
				at(s, "objects", "resource mengi_secret")["note"] = map[string]any{"type": "string", "input": "required", "output": "optional"}
			}, false},
			{"an argument that becomes optional", func(s map[string]any) {
				at(s, "objects", "resource mengi_secret")["name"] = map[string]any{"type": "string", "input": "optional", "output": "optional", "replaces": true}
			}, false},
			{"a write-only argument becomes readable", func(s map[string]any) {
				wo := at(s, "objects", "resource mengi_secret")["value_wo"].(map[string]any)
				delete(wo, "write_only")
				wo["output"] = "optional"
			}, false},
		},
		"pulumi.json": {
			{"a new resource", func(s map[string]any) {
				at(s, "resources")["mengi:index/thing:Thing"] = map[string]any{
					"inputProperties": map[string]any{"name": map[string]any{"type": "string"}},
					"requiredInputs":  []any{"name"},
				}
			}, true},
			{"a new optional input", func(s map[string]any) {
				r := at(s, "resources", deployment)
				r["inputProperties"].(map[string]any)["imagePullPolicy"] = map[string]any{"type": "string"}
				r["properties"].(map[string]any)["imagePullPolicy"] = map[string]any{"type": "string"}
			}, true},
			{"a new output", func(s map[string]any) {
				at(s, "resources", deployment, "properties")["fingerprint"] = map[string]any{"type": "string"}
			}, true},
			{"a removed input", func(s map[string]any) {
				delete(at(s, "resources", deployment, "inputProperties"), "replicas")
			}, false},
			{"an input becomes required", func(s map[string]any) {
				r := at(s, "resources", deployment)
				r["requiredInputs"] = append(r["requiredInputs"].([]any), "replicas")
			}, false},
			{"an input changes type", func(s map[string]any) {
				at(s, "resources", deployment, "inputProperties", "replicas")["type"] = "string"
			}, false},
		},
	}
	for file, fileCases := range cases {
		for _, tc := range fileCases {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				old := load(t, fixture(t, file))
				changed := fixture(t, file)
				tc.change(changed)
				changes, err := Diff(old, load(t, changed))
				if err != nil {
					t.Fatal(err)
				}
				if got := Additive(changes); got != tc.additive {
					lines := make([]string, len(changes))
					for i, c := range changes {
						lines[i] = c.String()
					}
					t.Errorf("Additive = %t, want %t; changes: %q", got, tc.additive, lines)
				}
				if tc.additive && slices.ContainsFunc(changes, func(c Change) bool { return c.Breaking }) {
					t.Errorf("additive diff holds a breaking change: %q", changes)
				}
			})
		}
	}
}
