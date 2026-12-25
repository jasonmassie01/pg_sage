package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// Enforce the error-writing boundary in production code. Do not inspect
// test servers, where simulated upstream failures include non-JSON replies.
func TestNoUnstructuredAPIErrors(t *testing.T) {
	files := token.NewFileSet()
	for _, root := range []string{".", "../../cmd/pg_sage_sidecar"} {
		err := filepath.WalkDir(root, func(path string, f fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if f.IsDir() {
				if path != root {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					switch fn := c.Fun.(type) {
					case *ast.Ident:
						if fn.Name == "jsonError" || fn.Name == "sreErrorCode" {
							t.Errorf("%v: use problem or denyCode", files.Position(c.Pos()))
						}
					case *ast.SelectorExpr:
						if id, ok := fn.X.(*ast.Ident); ok && id.Name == "http" && fn.Sel.Name == "Error" {
							t.Errorf("%v: use a structured problem", files.Position(c.Pos()))
						}
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
