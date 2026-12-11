// Command regenclassify classifies the schema diff of a regeneration pull
// request as additive or not.
//
//	regenclassify OLD NEW
//
// OLD and NEW are provider surfaces that cmd/providerschema writes, or
// Pulumi package schemas. Every change goes to stderr, one per line; stdout
// gets "additive" when the diff only grows the schema (new objects, optional
// arguments, readable outputs) and "not-additive" otherwise. The regen
// workflow (.github/workflows/regen.yml) enables auto-merge on the pull
// request only when the verdict is additive and its required checks are
// green; otherwise it labels the pull request needs-review.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/MengiCloud/terraform-provider-mengi/internal/surface"
)

const (
	additive    = "additive"
	notAdditive = "not-additive"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "regenclassify:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: regenclassify OLD NEW")
	}
	old, err := load(args[0])
	if err != nil {
		return err
	}
	new, err := load(args[1])
	if err != nil {
		return err
	}
	changes, err := surface.Diff(old, new)
	if err != nil {
		return err
	}
	for _, c := range changes {
		fmt.Fprintln(stderr, c)
	}
	verdict := additive
	if !surface.Additive(changes) {
		verdict = notAdditive
	}
	_, err = fmt.Fprintln(stdout, verdict)
	return err
}

func load(path string) (surface.Surface, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return surface.Surface{}, err
	}
	s, err := surface.Load(raw)
	if err != nil {
		return surface.Surface{}, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}
