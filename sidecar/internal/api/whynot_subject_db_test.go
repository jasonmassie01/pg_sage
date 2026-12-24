package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/mcp"
)

func TestWhyNotFindsStoredColumnAndTable(t *testing.T) {
	s := newWhyNotSetup(t, "approval", observedNow(), nil)
	s.seedIndexFinding(t)
	ident := "public.whynot_t(a)"
	seedFinding(t, s.ctx, "missing_fk_index", "table", ident, "")
	for _, object := range []string{"public.whynot_t", ident} {
		code, body, raw := getWhyNot(t, s.mux, "database=prod&category=missing_fk_index&object="+object)
		if code != http.StatusOK || body.link(t, "finding").Status != "pass" {
			t.Fatalf("missing table evidence for %q: %d %s", object, code, raw)
		}
	}
}

func TestWhyNotEmptyTableAndUnknownSubject(t *testing.T) {
	s := newWhyNotSetup(t, "approval", observedNow(), nil)
	s.seedIndexFinding(t)
	code, body, raw := getWhyNot(t, s.mux, "database=prod&object=public.whynot_t&category=missing_fk_index")
	if code != 200 || !strings.Contains(body.link(t, "finding").Sentence, "It last looked at") {
		t.Fatalf("missing observation time: %d %s", code, raw)
	}
	for _, tc := range []struct{ q, want string }{
		{"object=public.whynot_tt", "public.whynot_t"},
		{"category=missing_fk_inde", "missing_fk_index"},
		{"category=nonsense", "not found"},
	} {
		code, _, raw = getWhyNot(t, s.mux, "database=prod&"+tc.q)
		if code != 404 || !strings.Contains(raw, tc.want) {
			t.Fatalf("%q: %d %s", tc.q, code, raw)
		}
	}
	server := mcp.NewServer(whyNotOnlyBackend{WhyNotBackend: WhyNotMCP(s.mgr)}).
		WithDirectory(whyNotDirectory{"prod"})
	ctx := mcp.WithPrincipal(s.ctx, mcp.Principal{Actor: "user:1", Role: "operator"})
	if got, code := callWhyNotTool(t, server, ctx, `{"category":"nonsense"}`); code != -32004 {
		t.Fatalf("unknown category: %d %s", code, got)
	}
}

func TestWhyNotColumnIdentifierShapes(t *testing.T) {
	for object, ok := range map[string]bool{
		"public.items(order_id,sku)": true, "public.items()": false,
		"public.items(a,b);DROP": false, "public.items(a+b)": false} {
		if validWhyNotObject(object) != ok {
			t.Errorf("%q shape", object)
		}
	}
}
