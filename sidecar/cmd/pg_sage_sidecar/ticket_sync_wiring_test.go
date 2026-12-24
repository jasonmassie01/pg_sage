package main

import (
	"go/ast"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// Router assembly can be repeated before a server owns the lifecycle. It must
// never consume the process-wide sync.Once or query an identity-only pool.
func TestWireRouterTicketSyncRequiresServerOwnership(t *testing.T) {
	p := WireParams{Cfg: config.DefaultConfig()}
	if p.routerRuntime(nil, nil, nil, nil, nil, nil).CaseTicketSync {
		t.Fatal("assembling a router claimed the ticket worker")
	}
	p.CaseTicketSync = true
	if !p.routerRuntime(nil, nil, nil, nil, nil, nil).CaseTicketSync {
		t.Fatal("the server's ticket worker was not passed to the runtime")
	}
}

// The worker's real SQL, cancellation and retry paths are covered in cases.
func TestServerEnablesTicketSync(t *testing.T) {
	start := productionFunction(t, "startAPIServer")
	enabled := false
	ast.Inspect(start.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok || !compositeTypeIs(lit.Type, "WireParams") {
			return true
		}
		for _, el := range lit.Elts {
			pair, ok := el.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, k := pair.Key.(*ast.Ident)
			value, v := pair.Value.(*ast.Ident)
			if k && v && key.Name == "CaseTicketSync" && value.Name == "true" {
				enabled = true
			}
		}
		return false
	})
	if !enabled {
		t.Fatal("API startup must opt into ticket synchronization")
	}
}
