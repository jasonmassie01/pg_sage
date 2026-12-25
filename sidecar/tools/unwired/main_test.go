package main

import (
	"go/token"
	"go/types"
	"reflect"
	"testing"
)

func TestReviewRejectsNewAndStaleEntries(t *testing.T) {
	t.Parallel()
	hits := map[string]string{"func example.Open": "api.go:1", "type example.Rows": "rows.go:6"}
	allow := map[string]string{"type example.Rows": "archive", "table gone": "old reader"}
	want := []string{"api.go:1: func example.Open", "stale entry: table gone"}
	if got := violations(hits, allow); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if got := violations(nil, nil); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestReachabilityNeedsAReason(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"func example.A", "func example.A\t", "\twhy",
		"A\twhy\nA\tduplicate", "A\tused later"} {
		if _, err := parseAllow(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	got, err := parseAllow("# note\r\nfunc example.A\tpublic extension point\r\n")
	if err != nil || got["func example.A"] != "public extension point" {
		t.Fatal(got, err)
	}
}

func TestExportedNamesHaveSeparateReceivers(t *testing.T) {
	t.Parallel()
	p := types.NewPackage("example", "example")
	named := types.NewNamed(types.NewTypeName(token.NoPos, p, "Pages", nil), types.NewStruct(nil, nil), nil)
	recv := types.NewVar(token.NoPos, p, "p", types.NewPointer(named))
	sig := types.NewSignatureType(recv, nil, nil, nil, nil, false)
	method := types.NewFunc(token.NoPos, p, "Read", sig)
	if got := nameOf(method); got != "func example.Pages.Read" {
		t.Fatal(got)
	}
	if got := nameOf(named.Obj()); got != "type example.Pages" {
		t.Fatal(got)
	}
}

func TestTableReferencesNeedBothDirections(t *testing.T) {
	t.Parallel()
	g := newGraph()
	g.observeSQL("internal/schema", "CREATE TABLE IF NOT EXISTS sage.notes (id int)")
	g.observeSQL("internal/store", "INSERT INTO sage.notes VALUES (1)")
	if got := g.incompleteTables(); got["table sage.notes"] == "" {
		t.Fatalf("missing report %v", got)
	}
	g.observeSQL("internal/api", "SELECT 1 FROM sage.notes")
	if got := g.incompleteTables(); len(got) != 0 {
		t.Fatal(got)
	}
}
