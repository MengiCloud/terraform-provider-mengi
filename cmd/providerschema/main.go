// Command providerschema writes the provider's surface (every resource,
// data source and provider argument, with its type, whether it is required,
// and whether changing it replaces the resource) to the file it is given.
// The release workflow compares it with the last release's to choose the
// next version: see cmd/nextversion.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/MengiCloud/terraform-provider-mengi/internal/surface"
	"github.com/MengiCloud/terraform-provider-mengi/provider"
)

//go:generate go run . ../../provider-schema.json

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: providerschema <output file>")
		os.Exit(2)
	}
	s, err := surface.FromProvider(context.Background(), provider.New("schema")())
	if err == nil {
		var raw []byte
		if raw, err = surface.Marshal(s); err == nil {
			err = os.WriteFile(os.Args[1], raw, 0o644)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "providerschema:", err)
		os.Exit(1)
	}
}
