package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	terraformSchema = "../../internal/surface/testdata/terraform.json"
	pulumiSchema    = "../../internal/surface/testdata/pulumi.json"
)

// edited writes a copy of the schema at path with one text replaced.
func edited(t *testing.T, path, old, new string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(old)) {
		t.Fatalf("%s holds no %q", path, old)
	}
	out := filepath.Join(t.TempDir(), filepath.Base(path))
	if err := os.WriteFile(out, bytes.Replace(raw, []byte(old), []byte(new), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

func nextVersion(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := run(args, &stdout, &stderr)
	return strings.TrimSpace(stdout.String()), err
}

func TestNextVersion(t *testing.T) {
	// replicas, in mengi_deployment, becomes a string; status, in Pulumi's
	// Deployment, gains an optional input.
	tfBreaking := edited(t, terraformSchema, `"replicas": {
        "input": "optional",
        "output": "optional",
        "type": "number"`, `"replicas": {
        "input": "optional",
        "output": "optional",
        "type": "string"`)
	pulumiAddition := edited(t, pulumiSchema, `"inputProperties": {`, `"inputProperties": {
        "status": {"type": "string"},`)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"first release", nil, "v0.1.0"},
		{"nothing changed", []string{"-last", "v1.2.3", terraformSchema, terraformSchema}, "v1.2.4"},
		{"addition", []string{"-last", "v1.2.3", pulumiSchema, pulumiAddition}, "v1.3.0"},
		{"breaking change", []string{"-last", "v1.2.3", terraformSchema, tfBreaking}, "v2.0.0"},
		{"breaking change before 1.0", []string{"-last", "v0.4.1", terraformSchema, tfBreaking}, "v0.5.0"},
		{"the largest change of all pairs", []string{"-last", "v1.2.3",
			terraformSchema, tfBreaking, pulumiSchema, pulumiAddition}, "v2.0.0"},
		{"raise minor over a patch", []string{"-last", "v1.2.3", "-raise", "minor",
			terraformSchema, terraformSchema}, "v1.3.0"},
		{"raise never lowers a breaking change", []string{"-last", "v1.2.3", "-raise", "patch",
			terraformSchema, tfBreaking}, "v2.0.0"},
		{"raise major before 1.0 raises the minor", []string{"-last", "v0.4.1", "-raise", "major",
			terraformSchema, terraformSchema}, "v0.5.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := nextVersion(t, tc.args...)
			if err != nil || got != tc.want {
				t.Errorf("nextversion %v = %q, %v; want %s", tc.args, got, err, tc.want)
			}
		})
	}
}

func TestNextVersionRefuses(t *testing.T) {
	cutOff := filepath.Join(t.TempDir(), "cut-off.json")
	if err := os.WriteFile(cutOff, []byte(`{"format": 1, "kind": "terraform"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"a surface without objects":      {"-last", "v1.2.3", terraformSchema, cutOff},
		"schemas without a last version": {terraformSchema, terraformSchema},
		"a last version without schemas": {"-last", "v1.2.3"},
		"an odd number of schemas":       {"-last", "v1.2.3", terraformSchema},
		"schemas of different kinds":     {"-last", "v1.2.3", terraformSchema, pulumiSchema},
		"a missing schema":               {"-last", "v1.2.3", terraformSchema, "missing.json"},
		"a malformed last version":       {"-last", "1.2.3", terraformSchema, terraformSchema},
		"an unknown raise":               {"-last", "v1.2.3", "-raise", "huge", terraformSchema, terraformSchema},
		"a raise without a last release": {"-raise", "minor", terraformSchema, terraformSchema},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := nextVersion(t, args...); err == nil {
				t.Errorf("nextversion %v = %s, want an error", args, got)
			}
		})
	}
}
