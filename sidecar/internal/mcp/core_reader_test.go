package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCoreKeyVisibilityAndDirectCalls(t *testing.T) {
	t.Parallel()
	s := NewServer(nil).WithCoreReader(func(_ context.Context, r CoreRead) (any, error) {
		return map[string]any{"ok": r.Operation}, nil
	})
	p := Principal{Actor: "agent", Kind: KindAgent, Scopes: []Scope{ScopeRead, ScopePropose},
		Toolsets: []string{"core"}}
	ctx := WithPrincipal(context.Background(), p)
	list := s.toolsList(ctx, false)
	data, err := json.Marshal(list)
	var names []string
	for _, tool := range list["tools"].([]Tool) {
		names = append(names, tool.Name)
	}
	want := []string{"list_databases", "get_status", "list_issues", "get_issue", "top_queries",
		"explain_query", "whatif_index", "lint_migration", "request_change",
		"get_request_status", "report_source_fix"}
	slices.Sort(names)
	slices.Sort(want)
	if err != nil || len(data) > 16384 || !slices.Equal(names, want) {
		t.Fatalf("core names %v and %d bytes, %v", names, len(data), err)
	}
	out, failed := s.callTool(ctx, json.RawMessage(`{"name":"sre_list_slos"}`))
	msg, _ := json.Marshal(out)
	if failed != nil || !strings.Contains(string(msg), "not_in_toolset") ||
		!strings.Contains(string(msg), "incidents") {
		t.Fatalf("unexpected refusal: %s %v", msg, failed)
	}
	p.Toolsets = []string{"core", "incidents"}
	if !hasToolset(p, "sre_list_slos") || hasToolset(p, "ask_sage") {
		t.Fatal("adding incident tools changed the wrong toolsets")
	}
}

func TestCoreReadsValidateBeforeCalling(t *testing.T) {
	s := NewServer(nil).WithCoreReader(func(_ context.Context, r CoreRead) (any, error) {
		if len(r.Databases) != 1 || r.Databases[0] != "orders" || r.Limit != 20 {
			t.Fatalf("incorrect scope: %+v", r)
		}
		return "verified", nil
	})
	ctx := WithPrincipal(context.Background(), Principal{Actor: "k", Databases: []string{"orders"}})
	for _, raw := range []string{`{"limit":0}`, `{"limit":51}`, `{"state":"yes"}`,
		`{"urgency":"soon"}`, `{"database":"unrelated"}`, `{"extra":true}`} {
		if _, err := s.callCoreRead(ctx, "list_issues", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid list input %s", raw)
		}
	}
	out, err := s.callCoreRead(ctx, "list_issues", json.RawMessage("{}"))
	if err != nil || out != "verified" {
		t.Fatalf("no scoped reader: %v %v", out, err)
	}
}
