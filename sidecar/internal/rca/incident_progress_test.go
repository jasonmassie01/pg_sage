package rca

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/signalid"
)

func TestIndependentLockEpisodesAndCleanEvidence(t *testing.T) {
	e := testEngine()
	e.WithDatabaseName("sales")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	a, b := chainFinding(7, 1, 1, "active"), chainFinding(8, 2, 1, "active")
	a.Detail["locked_relation"] = "sales.orders"
	b.Detail["locked_relation"] = "sales.tickets"
	ctx := context.Background()
	seen := e.ObserveLockChains(ctx, []analyzer.Finding{a, b})
	if len(seen) != 2 {
		t.Fatalf("collapsed locks: %+v", seen)
	}
	old := map[string]string{}
	for _, x := range seen {
		if len(x.AffectedObjects) != 1 || !strings.Contains(x.RootCause, x.AffectedObjects[0]) {
			t.Fatalf("missing target: %+v", x)
		}
		old[x.AffectedObjects[0]] = x.ID
	}
	now = now.Add(30 * time.Second)
	c := chainFinding(9, 3, 1, "active")
	c.Detail["locked_relation"] = "sales.orders"
	got := e.ObserveLockChains(ctx, []analyzer.Finding{c})
	if len(got) != 1 || got[0].ID != old["sales.orders"] || !strings.Contains(got[0].RootCause, "9") {
		t.Fatalf("lost episode: %+v", got)
	}
	e.observeLockSilence(nil, true)
	now = now.Add(4 * time.Minute)
	e.observeLockSilence(nil, false)
	if len(e.ActiveIncidents()) != 2 {
		t.Fatal("read failure closed issue")
	}
	e.observeLockSilence(nil, true)
	now = now.Add(time.Minute)
	if !e.observeLockSilence(nil, true) || len(e.ActiveIncidents()) != 0 {
		t.Fatal("missed clear")
	}
}

func TestHoldReplicaWhenBehindAndMissing(t *testing.T) {
	s := &collector.Snapshot{CopyHistoryFailed: true}
	if !heldSignals(s)[signalid.ReplicationLagIncreasing] {
		t.Fatal("wrote false recovery")
	}
}

func TestConnectionsFollowMechanism(t *testing.T) {
	e := testEngine()
	before := quietSnapshot()
	before.System.MaxConnections = 100
	before.System.ClientBackends = 92
	after := *before
	after.System.IdleInTransaction = 80
	after.System.IdleInTxMaxSeconds = 8000
	e.AnalyzeContext(context.Background(), before, nil, testConfig(), nil)
	e.AnalyzeContext(context.Background(), &after, before, testConfig(), nil)
	n := 0
	for _, inc := range e.ActiveIncidents() {
		if containsSignal(inc.SignalIDs, signalid.ConnectionsHigh) {
			n++
			if !strings.Contains(inc.RootCause, "transaction") {
				t.Errorf("old cause: %s", inc.RootCause)
			}
		}
	}
	if n != 1 {
		t.Errorf("expected one pressure incident, got %d", n)
	}
}
