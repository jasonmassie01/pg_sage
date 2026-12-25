// Package testpolicy keeps historical exception counts from growing.
package testpolicy

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type allowance map[string]map[string]int

var genericName = regexp.MustCompile(`(?i)(coverage|boost|gap|wave|phase).*_test\.go$`)

func parseLedger(src string) (allowance, error) {
	out := allowance{}
	entries, names := 0, 0
	for i, line := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 || fields[0] == "" || fields[1] == "" || strings.TrimSpace(fields[3]) == "" {
			return nil, fmt.Errorf("provide file, target, count and a reason on line %d", i+1)
		}
		file, target := fields[0], fields[1]
		n, err := strconv.Atoi(fields[2])
		if err != nil || n < 1 || out[file][target] != 0 {
			return nil, fmt.Errorf("invalid count or duplicate %s in %s", target, file)
		}
		if target != "-" {
			entries++
		} else {
			names++
			if n != 1 || !strings.Contains(filepath.Base(file), "coverage") {
				return nil, fmt.Errorf("%s: only actual coverage behavior belongs in .test-names", file)
			}
		}
		if out[file] == nil {
			out[file] = map[string]int{}
		}
		out[file][target] = n
	}
	if names > 10 {
		return nil, fmt.Errorf("more than 10 coverage subjects in .test-names")
	}
	if entries > 60 {
		return nil, fmt.Errorf("more than 60 source-read exceptions")
	}
	return out, nil
}

// Resolve unambiguous declarations and Join calls in the file being read.
// Temp files, variables in loops and computed paths aren't static contracts.
type declarations map[string]ast.Expr

func declaredPaths(f *ast.File) declarations {
	d := declarations{}
	ast.Inspect(f, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Values) != 1 || len(spec.Names) != 1 {
			return true
		}
		key := spec.Names[0].Name
		if _, exists := d[key]; exists {
			d[key] = nil
		} else {
			d[key] = spec.Values[0]
		}
		return true
	})
	return d
}

func (d declarations) filename(expr ast.Expr, depth int) string {
	if depth > 8 {
		return ""
	}
	switch v := expr.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			name, err := strconv.Unquote(v.Value)
			if err == nil {
				return filepath.Base(name)
			}
		}
	case *ast.Ident:
		return d.filename(d[v.Name], depth+1)
	case *ast.CallExpr:
		sel, ok := v.Fun.(*ast.SelectorExpr)
		if ok && sel.Sel.Name == "Join" && len(v.Args) > 0 {
			return d.filename(v.Args[len(v.Args)-1], depth+1)
		}
	}
	return ""
}

func targets(path string, data []byte) (map[string]int, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	keys := map[string]int{}
	d := declaredPaths(f)
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "ReadFile" {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || (pkg.Name != "os" && pkg.Name != "ioutil") {
			return true
		}
		name := d.filename(call.Args[0], 0)
		switch filepath.Ext(name) {
		case ".go", ".md", ".yml", ".yaml":
			keys[name]++
		}
		return true
	})
	return keys, nil
}

func (a allowance) problems(path string, data []byte) []string {
	var out []string
	if genericName.MatchString(filepath.Base(path)) && a[path]["-"] == 0 {
		out = append(out, path+": name the tested behavior in the filename")
	}
	if !strings.Contains(string(data), "ReadFile") {
		return out
	}
	hits, err := targets(path, data)
	if err != nil {
		return append(out, err.Error())
	}
	for key, n := range hits {
		if n > a[path][key] {
			out = append(out, fmt.Sprintf("%s: reading %s %d times. Test behavior or justify "+
				"the specific contract in .source-tests", path, key, n))
		}
	}
	return out
}

func (a allowance) review(root string) ([]string, error) {
	var issues []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", "testdata", "dist", "node_modules", ".git", "web":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		issues = append(issues, a.problems(filepath.ToSlash(rel), data)...)
		return nil
	})
	return issues, err
}
