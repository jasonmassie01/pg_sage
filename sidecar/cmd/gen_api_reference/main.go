// Command gen_api_reference updates the route table in docs/api.md.
// Run from sidecar after updating the router registry snapshots.
package main

import (
	"fmt"
	"os"

	"github.com/pg-sage/sidecar/internal/api"
)

func main() {
	if err := generate("../docs/api.md", "internal/api/testdata/route_scopes.golden"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(guide, registry string) error {
	page, err := os.ReadFile(guide)
	if err != nil {
		return err
	}
	rows, err := os.ReadFile(registry)
	if err != nil {
		return err
	}
	out, err := api.RenderReference(string(page), string(rows))
	if err != nil {
		return err
	}
	return os.WriteFile(guide, []byte(out), 0644)
}
