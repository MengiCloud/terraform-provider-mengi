package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MengiCloud/terraform-provider-mengi/internal/surface"
)

// writeSurface marshals s to a file in the test's directory and returns its path.
func writeSurface(t *testing.T, dir, name string, s surface.Surface) string {
	t.Helper()
	raw, err := surface.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func resource(fields map[string]surface.Field) surface.Surface {
	return surface.Surface{
		Kind:    "terraform",
		Objects: map[string]map[string]surface.Field{"resource mengi_secret": fields},
	}
}

func classify(t *testing.T, oldPath, newPath string) (string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if err := run([]string{oldPath, newPath}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v", err)
	}
	return strings.TrimSpace(stdout.String()), stderr.String()
}

func TestRegenclassify(t *testing.T) {
	dir := t.TempDir()
	base := resource(map[string]surface.Field{
		"name":  {Type: "string", Input: surface.Required, Output: surface.Optional, Replaces: true},
		"value": {Type: "string", Input: surface.Optional, Output: surface.Optional, Sensitive: true},
	})
	oldPath := writeSurface(t, dir, "old.json", base)

	cases := []struct {
		name    string
		new     surface.Surface
		verdict string
		line    string
	}{
		{"no change", base, additive, ""},
		{"a new optional argument", resource(map[string]surface.Field{
			"name":  {Type: "string", Input: surface.Required, Output: surface.Optional, Replaces: true},
			"value": {Type: "string", Input: surface.Optional, Output: surface.Optional, Sensitive: true},
			"note":  {Type: "string", Input: surface.Optional, Output: surface.Optional},
		}), additive, `compatible: resource mengi_secret: note: added`},
		{"a new resource", surface.Surface{Kind: "terraform", Objects: map[string]map[string]surface.Field{
			"resource mengi_secret": base.Objects["resource mengi_secret"],
			"resource mengi_thing":  {"name": {Type: "string", Input: surface.Required, Output: surface.Optional}},
		}}, additive, `compatible: resource mengi_thing: added`},
		{"a removed argument", resource(map[string]surface.Field{
			"name": {Type: "string", Input: surface.Required, Output: surface.Optional, Replaces: true},
		}), notAdditive, `breaking: resource mengi_secret: value: removed`},
		{"a new required argument", resource(map[string]surface.Field{
			"name":  {Type: "string", Input: surface.Required, Output: surface.Optional, Replaces: true},
			"value": {Type: "string", Input: surface.Optional, Output: surface.Optional, Sensitive: true},
			"note":  {Type: "string", Input: surface.Required, Output: surface.Optional},
		}), notAdditive, `breaking: resource mengi_secret: note: added as a required argument`},
		{"an argument that becomes optional", resource(map[string]surface.Field{
			"name":  {Type: "string", Input: surface.Optional, Output: surface.Optional, Replaces: true},
			"value": {Type: "string", Input: surface.Optional, Output: surface.Optional, Sensitive: true},
		}), notAdditive, `compatible: resource mengi_secret: name: input changes from "required" to "optional"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newPath := writeSurface(t, dir, "new-"+strings.ReplaceAll(tc.name, " ", "-")+".json", tc.new)
			verdict, changes := classify(t, oldPath, newPath)
			if verdict != tc.verdict {
				t.Errorf("verdict = %q, want %q; changes:\n%s", verdict, tc.verdict, changes)
			}
			if tc.line != "" && !strings.Contains(changes, tc.line) {
				t.Errorf("changes lack %q:\n%s", tc.line, changes)
			}
		})
	}
}

// A Pulumi package schema classifies the same way, read through surface.Load.
func TestRegenclassifyPulumiSchema(t *testing.T) {
	dir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "surface", "testdata", "pulumi.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "schema.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	verdict, changes := classify(t, path, path)
	if verdict != additive || changes != "" {
		t.Errorf("verdict = %q with changes %q, want additive with none", verdict, changes)
	}
}

func TestRegenclassifyRefusesDifferentKindsAndBadUsage(t *testing.T) {
	dir := t.TempDir()
	oldPath := writeSurface(t, dir, "old.json", resource(nil))
	pulumi := writeSurface(t, dir, "new.json", surface.Surface{Kind: "pulumi", Objects: map[string]map[string]surface.Field{}})
	var stdout, stderr bytes.Buffer
	if err := run([]string{oldPath, pulumi}, &stdout, &stderr); err == nil {
		t.Error("comparing a terraform surface with a pulumi one succeeded")
	}
	if err := run([]string{oldPath}, &stdout, &stderr); err == nil {
		t.Error("one argument succeeded")
	}
}
