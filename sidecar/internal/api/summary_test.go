package api

import (
	"github.com/pg-sage/sidecar/internal/cases"
	"testing"
)

func TestInitialSummaryMatchesNormalEventKeys(t *testing.T) {
	c := cases.Case{DatabaseName: "db", SourceType: cases.SourceIncidentType, SourceIDs: []string{"123"},
		ID: "incident:db:q:123", State: cases.StateOpen, Severity: cases.SeverityCritical, Title: "Act now"}
	ev, ok := summaryAlert(c)
	if !ok || ev.DedupKey != "incident:db:123" || ev.Card == nil || ev.Card.ID != c.ID {
		t.Fatalf("%+v", ev)
	}
	c.SourceType = "finding"
	c.ID = "finding:db:locks:table:public.t"
	ev, ok = summaryAlert(c)
	if !ok || ev.DedupKey != "finding:db:locks:public.t" {
		t.Fatalf("%+v", ev)
	}
	c.Severity = cases.SeverityWarning
	if _, ok = summaryAlert(c); ok {
		t.Fatal("non-urgent issue sent")
	}
	c.Severity = cases.SeverityCritical
	c.State = cases.StateResolved
	if _, ok = summaryAlert(c); ok {
		t.Fatal("closed issue sent")
	}
}
