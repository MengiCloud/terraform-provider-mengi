// Command nextversion prints the version the next release gets.
//
//	nextversion [-last vX.Y.Z] [OLD NEW]...
//
// Without -last there is no release yet, and the first is v0.1.0. With it,
// nextversion compares each pair of schemas, OLD from the last release and
// NEW from the one to make, and raises -last by the largest change a pair
// shows: the major for a breaking change, the minor for any other change of
// the schema, the patch for none. Before 1.0 the minor counts as the major:
// a breaking change raises the minor, anything else the patch.
//
// A schema is a provider surface that cmd/providerschema writes, or a Pulumi
// package schema. The changes go to stderr, one per line.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/MengiCloud/terraform-provider-mengi/internal/surface"
)

const firstVersion = "v0.1.0"

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "nextversion:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("nextversion", flag.ContinueOnError)
	flags.SetOutput(stderr)
	last := flags.String("last", "", "the last release's version, vX.Y.Z; unset when there is none")
	if err := flags.Parse(args); err != nil {
		return err
	}
	pairs := flags.Args()
	switch {
	case *last == "" && len(pairs) > 0:
		return fmt.Errorf("schemas to compare but no -last version")
	case *last == "":
		fmt.Fprintln(stderr, "no release yet")
		_, err := fmt.Fprintln(stdout, firstVersion)
		return err
	case len(pairs) == 0 || len(pairs)%2 != 0:
		return fmt.Errorf("want pairs of schemas OLD NEW, got %d files", len(pairs))
	}
	bump := surface.Patch
	for i := 0; i < len(pairs); i += 2 {
		changes, err := diffFiles(pairs[i], pairs[i+1])
		if err != nil {
			return err
		}
		for _, c := range changes {
			fmt.Fprintln(stderr, c)
		}
		bump = max(bump, surface.BumpFor(changes))
	}
	next, err := surface.Next(*last, bump)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "%s change since %s\n", bump, *last)
	_, err = fmt.Fprintln(stdout, next)
	return err
}

func diffFiles(oldPath, newPath string) ([]surface.Change, error) {
	old, err := load(oldPath)
	if err != nil {
		return nil, err
	}
	new, err := load(newPath)
	if err != nil {
		return nil, err
	}
	return surface.Diff(old, new)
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
