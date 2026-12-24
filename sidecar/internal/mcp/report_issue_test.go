package mcp

import (
	"context"
	"encoding/json"
	"testing"
)

// The app reader is responsible for finding lookup. Here the callback asserts
// the exact registration it received. No concurrent state is shared.
func TestSourceFixUsesTheIssueSeenByThisAgent(t *testing.T) {
	p := Principal{Databases: []string{"shop"}}
	ctx := WithDatabase(WithPrincipal(t.Context(), p), "shop")
	reads := 0
	s := &Server{core: func(_ context.Context, r CoreRead) (any, error) {
		reads++
		if r.Operation != "source_finding" || r.Database != "shop" || len(r.Databases) != 1 ||
			r.Databases[0] != "shop" {
			t.Fatal(r)
		}
		if r.IssueID != "orders/1" {
			return nil, ErrIssueMissing
		}
		return int64(37), nil
	}}
	raw := json.RawMessage(`{"issue_id":"orders/1","stage":"status"}`)
	got, err := s.resolveReport(ctx, raw)
	var in reportArgs
	if err != nil || json.Unmarshal(got, &in) != nil || in.FindingID != 37 || in.Stage != "status" {
		t.Fatalf("%v %s", err, got)
	}
	for _, bad := range []string{`{"issue_id":""}`, `{"issue_id":"orders/1","finding_id":37}`,
		`{"issue_id":null}`, `{"issue_id":{}}`} {
		if _, err := s.resolveReport(ctx, []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := s.resolveReport(WithDatabase(ctx, "billing"), raw); err == nil || reads != 1 {
		t.Fatalf("outside registration: %v (%d reads)", err, reads)
	}
	if _, err := s.resolveReport(ctx, []byte(`{"issue_id":"missing"}`)); err == nil || reads != 2 {
		t.Fatalf("missing issue: %v (%d reads)", err, reads)
	}
	old := json.RawMessage(`{"finding_id":5,"stage":"status"}`)
	if got, err := s.resolveReport(ctx, old); err != nil || string(got) != string(old) || reads != 2 {
		t.Fatalf("legacy binding changed: %v", err)
	}
}
