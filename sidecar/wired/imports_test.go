//go:build wired

package wired

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// This is a structural property of the test kit. It needs no network or data.
func TestWired_QA01_UseOnlyPublicInterfaces(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 2 {
		t.Fatal(files, err)
	}
	for _, file := range files {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(path, "/internal/") && path != "github.com/pg-sage/sidecar/internal/testdb" {
				t.Errorf("%s supplies a private dependency: %s", file, path)
			}
		}
	}
}
