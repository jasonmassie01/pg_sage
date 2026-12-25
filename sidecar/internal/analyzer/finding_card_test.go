package analyzer

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The cycle is single-threaded. Exercise the actual event payload, including
// the fields copied to an external webhook and to the retry queue.
func TestFindingDispatchKeepsOnlyDisplayEvidence(t *testing.T) {
	a, _, _ := resolveNotifyAnalyzer(nil)
	d := &alertingDispatcher{}
	a.WithDispatcher(d)
	a.dispatchFindingAlerts(context.Background(), UpsertResult{Opened: []Finding{{
		Title: "Cannot finish a check", Category: "failed_check", Severity: "critical",
		ObjectType: "table", ObjectIdentifier: "public.t", RuleID: "check-a",
		Detail: map[string]any{"diagnostic": "do not send", "urgency": "now"},
	}}})
	if len(d.events) != 1 {
		t.Fatalf("got %d events", len(d.events))
	}
	evt := d.events[0]
	if evt.Card == nil || evt.Card.ID != "finding:orders:failed_check:table:public.t:check-a" ||
		evt.Card.Title != "Cannot finish a check" || evt.Card.Database != "orders" {
		t.Fatalf("card %#v", evt.Card)
	}
	b, err := json.Marshal(evt)
	if err != nil || strings.Contains(string(b), "do not send") {
		t.Fatal("raw evidence left database")
	}
}
