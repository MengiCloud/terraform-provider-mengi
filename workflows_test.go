package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A job that checks out with a token and then runs code from the pull
// request lets that code read the token, if the checkout leaves it in the
// clone's .git/config, which is actions/checkout's default.
func TestCheckoutsDoNotKeepTheirToken(t *testing.T) {
	files, err := filepath.Glob(".gitea/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Jobs map[string]struct {
				Steps []struct {
					Uses string            `yaml:"uses"`
					With map[string]string `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for name, job := range workflow.Jobs {
			for i, step := range job.Steps {
				if !strings.HasPrefix(step.Uses, "actions/checkout@") || step.With["token"] == "" {
					continue
				}
				if step.With["persist-credentials"] != "false" {
					t.Errorf("%s: job %s, step %d checks out with a token but keeps it: set persist-credentials: false",
						file, name, i+1)
				}
			}
		}
	}
}
