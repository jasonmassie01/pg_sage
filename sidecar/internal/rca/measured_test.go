package rca

import (
	"testing"
	"time"
)

func TestMeasuredEpisodeRequiresConfirmedRecovery(t *testing.T) {
	e := testEngine()
	e.WithDatabaseName("shop")
	now := time.Now().UTC()
	item := MeasuredProblem{Signal: "goal_missed", Subject: "checkout", Title: "Checkout fails too often.",
		Evidence: "Push shows a fast burn.", At: now, Active: true, Known: true}
	if !e.observeMeasured(item) {
		t.Fatal("missed opening")
	}
	first := e.ActiveIncidents()[0]
	item.At = now.Add(time.Minute)
	e.observeMeasured(item)
	item.Known = false
	item.Active = false
	e.observeMeasured(item)
	e.gracePeriodLeft = 0
	for range 10 {
		e.autoResolve(nil)
	}
	got := e.ActiveIncidents()
	if len(got) != 1 || got[0].ID != first.ID || got[0].DatabaseName != "shop" ||
		got[0].Severity != "critical" || got[0].RecommendedSQL != "" {
		t.Fatalf("lost issue: %+v", got)
	}
	item.Known = true
	item.Subject = "cart"
	if e.observeMeasured(item) {
		t.Fatal("closed a different goal")
	}
	item.Subject = "checkout"
	item.At = now.Add(2 * time.Minute)
	if !e.observeMeasured(item) || len(e.ActiveIncidents()) != 0 {
		t.Fatal("missing recovery")
	}
	if e.observeMeasured(MeasuredProblem{}) {
		t.Fatal("invalid episode")
	}
}
