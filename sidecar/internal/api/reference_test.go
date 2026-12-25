package api

import (
	"os"
	"strings"
	"testing"
)

// Every registry row is tested against each real deployment in the router
// suite. This checks its published form and each missing-field failure.
func TestReferenceIsCurrent(t *testing.T) {
	routes, err := os.ReadFile(routeScopesGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("../../../docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	body, err := RenderReference(string(page), string(routes))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(page), "\r\n", "\n") != body {
		t.Fatal("API reference changed. From sidecar run go run ./cmd/gen_api_reference")
	}
	for _, word := range []string{"GET /api/v1/issues", "aggregate", "POST /api/v1/agents/connect",
		"GET /api/v1/audit/verify", "session_ended", "wrong_method", "too_many_requests"} {
		if !strings.Contains(body, word) {
			t.Errorf("missing %s", word)
		}
	}
}

func TestReferenceRejectsInvalidRows(t *testing.T) {
	page := referenceStart + "\n" + referenceEnd
	for _, bad := range []string{"", "x", "x GET /api/v1/missing gate:viewer scope:aggregate",
		"x GET /api/v1/issues gate: scope:aggregate", "x GET /api/v1/issues gate:viewer scope:"} {
		if body, err := RenderReference(page, bad); err == nil || body != "" {
			t.Errorf("accepted invalid registry row %q", bad)
		}
	}
	row := "all GET /api/v1/issues gate:viewer scope:aggregate"
	got, err := RenderReference(page, row+"\n"+row)
	if err != nil || strings.Count(got, "GET /api/v1/issues") != 1 {
		t.Fatalf("duplicate routes: %q %v", got, err)
	}
	if s, e := RenderReference("", row); s != "" || e == nil {
		t.Errorf("missing markers accepted")
	}
}
