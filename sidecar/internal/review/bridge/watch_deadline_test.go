package bridge_test

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

// Use an actual approved pilot so the start time comes from execution and
// cannot be inferred from a proposal timestamp or browser time.
func TestLinkShowsOnlyTheExecutedWatchDeadline(t *testing.T) {
	f := review(t)
	link := f.propose(t)
	if link.WatchUntil != nil || link.ActionID != nil {
		t.Fatalf("unapproved proposal started a watch %+v", link)
	}
	f.approve(t, link)
	ctx := t.Context()
	now := time.Now()
	engine := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
	if err := engine.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	f.assertAppliedOnce(t, link.PlanID)
	p, err := f.store.Get(ctx, link.PlanID)
	if err != nil || len(p.Steps) != 1 || p.Steps[0].Runtime.ExecutedAt == nil {
		t.Fatalf("missing executed step %v %v", p, err)
	}
	want := p.Steps[0].Runtime.ExecutedAt.Add(time.Hour)
	got, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || got == nil || got.ActionID == nil || got.WatchUntil == nil ||
		!got.WatchUntil.Equal(want) {
		t.Fatalf("deadline %v, got %+v, %v", want, got, err)
	}
	other, err := bridge.Lookup(ctx, f.Pool, f.Database+"_other", f.id)
	if err != nil || other != nil {
		t.Fatalf("cross-database watch %+v %v", other, err)
	}
}
