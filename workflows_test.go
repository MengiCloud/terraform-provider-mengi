package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// actions/checkout leaves the token it was given, github.token when none,
// in the clone's .git/config by default, where the code from the pull
// request that the job runs next can read it.
func TestCheckoutsDoNotKeepTheirToken(t *testing.T) {
	files, err := filepath.Glob(".github/workflows/*.yml")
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
				if !strings.HasPrefix(step.Uses, "actions/checkout@") {
					continue
				}
				if step.With["persist-credentials"] != "false" {
					t.Errorf("%s: job %s, step %d keeps its token in the clone: set persist-credentials: false",
						file, name, i+1)
				}
			}
		}
	}
}

// Stands in for gh in the decide step: every required check passed, and the
// pull request is in $STATE. It logs the mutations it is asked for.
const fakeGH = `#!/bin/bash
case "$*" in
  "pr view"*baseRefOid*)       printf 'main\tbase\n' ;;
  "pr view"*headRefOid*)       echo head ;;
  "pr view"*baseRefName*)      echo main ;;
  "pr view"*mergeStateStatus*) echo "$STATE" ;;
  "pr view"*)                  echo id ;;
  "pr checks"*)                echo '[{"name":"check","bucket":"pass"}]' ;;
  *enablePullRequestAutoMerge*) echo arm >> "$CALLS" ;;
  *mergePullRequest*)          echo merge >> "$CALLS" ;;
esac
`

// GitHub refuses to arm auto-merge on a pull request it would merge now, and
// the decide job's own pending check keeps that state at UNSTABLE.
func TestRegenMergesWhatGitHubWouldNotArm(t *testing.T) {
	raw, err := os.ReadFile(".github/workflows/regen.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	steps := workflow.Jobs["decide"].Steps
	if len(steps) != 1 {
		t.Fatalf("the decide job has %d steps; want 1", len(steps))
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	for state, want := range map[string]string{"CLEAN": "merge", "UNSTABLE": "merge", "BLOCKED": "arm"} {
		t.Run(state, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			cmd := exec.Command("bash", "-c", steps[0].Run)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "STATE="+state, "CALLS="+calls,
				"PR=1", "HEAD=head", "BASE=base", "VERDICT=additive", "REGEN_TOKEN=", "GITHUB_REPOSITORY=o/r")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got, err := os.ReadFile(calls)
			if err != nil || strings.TrimSpace(string(got)) != want {
				t.Errorf("mutations = %q (%v); want %q", got, err, want)
			}
		})
	}
}
