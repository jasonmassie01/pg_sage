package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

type graph struct {
	objects               map[types.Object]string
	used                  map[types.Object]bool
	methods               map[string]bool
	tables, reads, writes map[string]bool
}

func newGraph() *graph {
	return &graph{objects: map[types.Object]string{}, used: map[types.Object]bool{},
		methods: map[string]bool{}, tables: map[string]bool{}, reads: map[string]bool{},
		writes: map[string]bool{}}
}

func (g *graph) inspect(p *packages.Package) {
	for _, o := range p.TypesInfo.Uses {
		if f, ok := o.(*types.Func); ok {
			o = f.Origin()
		}
		g.used[o] = true
	}
	for _, typ := range p.TypesInfo.Types {
		if it, ok := typ.Type.(*types.Interface); ok {
			for i := 0; i < it.NumMethods(); i++ {
				g.methods[it.Method(i).Name()] = true
			}
		}
	}
	for _, file := range p.Syntax {
		if ast.IsGenerated(file) {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.FuncDecl:
				g.record(p, v.Name)
			case *ast.TypeSpec:
				g.record(p, v.Name)
			case *ast.BasicLit:
				if v.Kind == token.STRING && strings.Contains(v.Value, "sage.") {
					if s, err := strconv.Unquote(v.Value); err == nil {
						g.observeSQL(p.PkgPath, s)
					}
				}
			}
			return true
		})
	}
}

func (g *graph) record(p *packages.Package, id *ast.Ident) {
	if !id.IsExported() || strings.Contains(p.PkgPath, "/testsupport/") {
		return
	}
	o := p.TypesInfo.Defs[id]
	if o == nil || o.Pkg() == nil {
		return
	}
	g.objects[o] = p.Fset.PositionFor(o.Pos(), false).String()
}

func (g *graph) unused() map[string]string {
	hits := g.incompleteTables()
	for obj, pos := range g.objects {
		if g.used[obj] {
			continue
		}
		if f, ok := obj.(*types.Func); ok && f.Signature().Recv() != nil &&
			g.methods[obj.Name()] {
			continue
		}
		hits[nameOf(obj)] = pos
	}
	return hits
}

var tableUse = regexp.MustCompile(`(?i)\b(CREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?|` +
	`INSERT\s+INTO|COPY|UPDATE|DELETE\s+FROM|FROM|JOIN)\s+sage\.([a-z_0-9]+)`)

func (g *graph) observeSQL(pkg, s string) {
	schema := strings.HasSuffix(pkg, "/schema")
	for _, m := range tableUse.FindAllStringSubmatch(s, -1) {
		n := strings.ToLower(m[2])
		switch op := strings.ToUpper(m[1]); {
		case schema && strings.HasPrefix(op, "CREATE"):
			g.tables[n] = true
		case schema:
			continue
		case op == "FROM" || op == "JOIN":
			g.reads[n] = true
		case !strings.HasPrefix(op, "CREATE"):
			g.writes[n] = true
		}
	}
}

func (g *graph) incompleteTables() map[string]string {
	hits := map[string]string{}
	for name := range g.tables {
		k := "table sage." + name
		switch {
		case !g.reads[name] && !g.writes[name]:
			hits[k] = "no literal read or write"
		case !g.reads[name]:
			hits[k] = "no literal read"
		case !g.writes[name]:
			hits[k] = "no literal write"
		}
	}
	return hits
}
