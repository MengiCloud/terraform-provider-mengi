package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scripts/next-version.sh chooses each release's version, and the release
// workflow refuses a pushed tag that differs from it. It runs here in a new
// repository holding a copy of this one's files, so that tags and commits
// can be made freely.
func TestNextVersionScript(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the provider several times")
	}
	repo := t.TempDir()
	files, err := exec.Command("git", "ls-files").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range strings.Fields(string(files)) {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, filepath.Dir(file)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, file), raw, info.Mode()); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) (string, string, error) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = repo
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return strings.TrimSpace(stdout.String()), stderr.String(), err
	}
	git := func(args ...string) {
		t.Helper()
		args = append([]string{"-c", "user.name=test", "-c", "user.email=test@example.com",
			"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
		if _, stderr, err := run("git", args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, stderr)
		}
	}
	commit := func(message string) {
		t.Helper()
		git("add", "-A")
		git("commit", "--no-verify", "--allow-empty", "-q", "-m", message)
	}
	next := func(want string) string {
		t.Helper()
		got, stderr, err := run("scripts/next-version.sh")
		if err != nil || got != want {
			t.Fatalf("next-version.sh = %q, %v; want %s\n%s", got, err, want, stderr)
		}
		return stderr
	}
	// renameReplicas renames an argument of mengi_deployment, a breaking
	// change.
	renameReplicas := func() {
		t.Helper()
		path := filepath.Join(repo, "provider", "deployment_resource.go")
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		old := []byte(`"replicas": schema.Int64Attribute{`)
		if !bytes.Contains(src, old) {
			t.Fatalf("%s has no %s", path, old)
		}
		src = bytes.Replace(src, old, []byte(`"replica_count": schema.Int64Attribute{`), 1)
		if err := os.WriteFile(path, src, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-q")
	commit("first")
	next("v0.1.0")
	// A tag on HEAD is the release being made, not the last one.
	git("tag", "v0.1.0")
	next("v0.1.0")

	commit("a fix")
	if changes := next("v0.1.1"); !strings.Contains(changes, "patch change since v0.1.0") {
		t.Errorf("changes %q; want a patch change", changes)
	}
	// A reviewer can raise the computed bump, never lower it. Before 1.0 the
	// major counts as the minor, so --raise major is the way to raise there.
	if got, stderr, err := run("scripts/next-version.sh", "--raise", "major"); err != nil || got != "v0.2.0" {
		t.Errorf("next-version.sh --raise major = %q, %v; want v0.2.0\n%s", got, err, stderr)
	}
	if got, stderr, err := run("scripts/next-version.sh", "--raise", "patch"); err != nil || got != "v0.1.1" {
		t.Errorf("next-version.sh --raise patch = %q, %v; want v0.1.1\n%s", got, err, stderr)
	}

	renameReplicas()
	if _, stderr, err := run("scripts/next-version.sh"); err == nil ||
		!strings.Contains(stderr, "provider-schema.json is not the provider's") {
		t.Errorf("next-version.sh with a stale provider-schema.json: %v\n%s; want it refused", err, stderr)
	}
	if _, stderr, err := run("go", "run", "./cmd/providerschema", "provider-schema.json"); err != nil {
		t.Fatalf("providerschema: %v\n%s", err, stderr)
	}
	commit("rename replicas")
	changes := next("v0.2.0")
	if !strings.Contains(changes, "breaking: resource mengi_deployment: replicas: removed") {
		t.Errorf("changes %q; want replicas removed as breaking", changes)
	}
	if got, stderr, err := run("scripts/next-version.sh", "--raise", "patch"); err != nil || got != "v0.2.0" {
		t.Errorf("next-version.sh --raise patch on a breaking change = %q, %v; want v0.2.0\n%s", got, err, stderr)
	}

	// The highest release counts, and from 1.0 a breaking change is major.
	git("tag", "v1.4.0", "HEAD~1")
	next("v2.0.0")
	if got, stderr, err := run("scripts/next-version.sh", "--raise", "minor"); err != nil || got != "v2.0.0" {
		t.Errorf("next-version.sh --raise minor on a major = %q, %v; want v2.0.0\n%s", got, err, stderr)
	}
	if last, stderr, err := run("scripts/next-version.sh", "--last"); err != nil || last != "v1.4.0" {
		t.Errorf("next-version.sh --last = %q, %v; want v1.4.0\n%s", last, err, stderr)
	}

	// The release scripts ask GitHub, through gh, whether a release is
	// published; this gh knows v0.1.0 as published, v0.0.9 as an error, and
	// nothing else.
	bin := t.TempDir()
	fakeGH := `#!/bin/sh
case "$*" in
*/releases/tags/v0.1.0\ *) echo https://github.com/x/releases/v0.1.0 ;;
*/releases/tags/v0.0.9\ *) echo "gh: Bad credentials (HTTP 401)" >&2; exit 1 ;;
*'tag_name == "v1.5.0"'*) echo 7 ;;
*'tag_name == "v1.6.0"'*) echo 8; echo 9 ;;
*/releases/7/assets\ *) cat "$FAKE_ASSETS" ;;
*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for tag, want := range map[string]int{"v0.1.0": 0, "v1.4.0": 1, "v0.0.9": 2} {
		_, stderr, err := run("scripts/release/published.sh", tag)
		if got := exitCode(err); got != want {
			t.Errorf("published.sh %s exits %d, want %d\n%s", tag, got, want, stderr)
		}
	}
	if _, stderr, err := run("scripts/release/check-last-release.sh"); err == nil ||
		!strings.Contains(stderr, "v1.4.0, the last release tag before this commit, has no published release") {
		t.Errorf("check-last-release.sh with v1.4.0 unpublished: %v\n%s; want it refused", err, stderr)
	}
	// The draft about to be published must hold exactly the files built.
	dist := t.TempDir()
	var assets strings.Builder
	for _, f := range []string{"linux_amd64.zip", "SHA256SUMS", "SHA256SUMS.sig", "manifest.json"} {
		f = "terraform-provider-mengi_1.5.0_" + f
		content := []byte("content of " + f)
		if err := os.WriteFile(filepath.Join(dist, f), content, 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&assets, "%s sha256:%x\n", f, sha256.Sum256(content))
	}
	fakeAssets := filepath.Join(t.TempDir(), "assets")
	t.Setenv("FAKE_ASSETS", fakeAssets)
	checkAssets := func(tag, remote, wantErr string) {
		t.Helper()
		if err := os.WriteFile(fakeAssets, []byte(remote), 0o644); err != nil {
			t.Fatal(err)
		}
		_, stderr, err := run("scripts/release/check-release-assets.sh", tag, dist)
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(stderr, wantErr)) {
			t.Errorf("check-release-assets.sh %s with %q: %v\n%s; want error %q", tag, remote, err, stderr, wantErr)
		}
	}
	checkAssets("v1.5.0", assets.String(), "")
	checkAssets("v1.5.0", assets.String()+"terraform-provider-mengi_1.5.0_plan9_amd64.zip sha256:00\n", "does not hold exactly")
	checkAssets("v1.5.0", strings.Replace(assets.String(), "sha256:", "sha256:0", 1), "does not hold exactly")
	checkAssets("v1.6.0", assets.String(), "releases, not one")

	git("tag", "-d", "v1.4.0")
	if out, stderr, err := run("scripts/release/check-last-release.sh"); err != nil || out != "v0.1.0 is published" {
		t.Errorf("check-last-release.sh with v0.1.0 published = %q, %v\n%s", out, err, stderr)
	}

	// A release tag on HEAD must be the one being released: the version is
	// computed without the tags on HEAD, so a rerun that selects a lower
	// version would otherwise publish a second version of the same commit.
	git("tag", "v9.9.9")
	if _, stderr, err := run("scripts/release/check-head-tags.sh", "v9.9.9"); err != nil {
		t.Errorf("check-head-tags.sh v9.9.9 on HEAD tagged v9.9.9: %v\n%s", err, stderr)
	}
	if _, stderr, err := run("scripts/release/check-head-tags.sh", "v1.0.0"); err == nil ||
		!strings.Contains(stderr, "v9.9.9") {
		t.Errorf("check-head-tags.sh v1.0.0 on HEAD tagged v9.9.9: %v\n%s, want it refused", err, stderr)
	}
	git("tag", "-d", "v9.9.9")

	// A shallow clone has not the tags of earlier commits.
	shallow := filepath.Join(t.TempDir(), "shallow")
	git("clone", "-q", "--depth", "1", "file://"+repo, shallow)
	cmd := exec.Command("scripts/next-version.sh")
	cmd.Dir = shallow
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "shallow") {
		t.Errorf("next-version.sh in a shallow clone: %v\n%s; want it refused", err, out)
	}
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}
