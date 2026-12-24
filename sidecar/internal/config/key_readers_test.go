package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A cheap source-only guard against settings with no consumer. Use reflected
// Go fields and selector nodes (never comments, literals or struct tags). A
// field accessed through its owning config type's getter also counts if that
// method has a selector outside config. This is a necessary condition: shared
// field names can still mask a missing reader. Behavior tests remain essential.
// No concurrent state or database activity in this source inventory.
func TestEveryKeyHasAReader(t *testing.T) {
	refs := readerReferences(t)
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, prefix string) {
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct {
			return
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if !f.IsExported() || tag == "" || tag == "-" {
				continue
			}
			key := prefix + tag
			ft := f.Type
			if ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct {
				walk(ft.Elem(), key+"[].")
				continue
			}
			if ft.Kind() == reflect.Struct {
				walk(ft, key+".")
				continue
			}
			if refs.fields[f.Name] || readerException(key) != "" {
				continue
			}
			found := false
			for _, name := range refs.getters[typ.Name()+"."+f.Name] {
				if refs.fields[name] {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s (%s.%s) has no reader. Wire it or document its owner.", key, typ.Name(), f.Name)
			}
		}
	}
	walk(reflect.TypeOf(Config{}), "")
}

func readerException(key string) string {
	if SettingRetired(key) {
		return "Recognized only for upgrade guidance"
	}
	switch key {
	case "api.access_log", "api.database_grants", "api.migration_lint_rate_per_minute",
		"api.trusted_origins", "api.trusted_proxies":
		return "Request authorization and middleware in internal/api"
	case "llm.index_optimizer.write_heavy_ratio_pct":
		return "copyLegacyOptimizerTuning migrates this into llm.optimizer.write_heavy_ratio_pct"
	case "review.fleet_deep_max":
		return "Retired scheduled reviews. ReviewConfig.validate still checks legacy files."
	case "llm.daily_tokens":
		return "selectDailyLimit makes this the effective ceiling before wiring clients"
	case "postgres.url", "meta_db.url":
		return "Expanded into connection fields by the configuration loader"
	}
	return ""
}

type references struct {
	fields  map[string]bool
	getters map[string][]string
}

func readerReferences(t *testing.T) references {
	t.Helper()
	root := filepath.Join("..", "..")
	refs := references{map[string]bool{}, map[string][]string{}}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch rel {
			case ".", "internal", "cmd", "pkg":
				return nil
			case "internal/store", "cmd/gen_config_meta":
				return filepath.SkipDir
			}
			if !strings.Contains(rel, "/") || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if strings.HasPrefix(rel, "internal/config/") {
			refs.recordGetters(file)
		} else {
			visitSelectors(file, func(name string) { refs.fields[name] = true })
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

func visitSelectors(node ast.Node, visit func(string)) {
	ast.Inspect(node, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			visit(s.Sel.Name)
		}
		return true
	})
}

func (r references) recordGetters(file *ast.File) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Body == nil || !fn.Name.IsExported() {
			continue
		}
		typ := fn.Recv.List[0].Type
		if ptr, ok := typ.(*ast.StarExpr); ok {
			typ = ptr.X
		}
		id, ok := typ.(*ast.Ident)
		if !ok {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			owner := id.Name
			// Config.RollsUpBriefings and similar getters read a child section.
			if parent, nested := sel.X.(*ast.SelectorExpr); nested && owner == "Config" {
				if section, exists := reflect.TypeOf(Config{}).FieldByName(parent.Sel.Name); exists {
					owner = section.Type.Name()
				}
			}
			key := owner + "." + sel.Sel.Name
			r.getters[key] = append(r.getters[key], fn.Name.Name)
			return true
		})
	}
}
