package bridge_test

import (
	"context"
	"errors"
	"os"
	"testing"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m.Run, "internal/review/bridge")) }

func TestBridgeBoundaries(t *testing.T) {
	ctx := context.Background()
	if l, err := bridge.Propose(ctx, nil, "", 0, false); err != nil || l != nil {
		t.Fatalf("disabled bridge: %+v %v", l, err)
	}
	if l, err := bridge.Propose(ctx, nil, "db", 1, true); err == nil || l != nil {
		t.Fatalf("missing pool: %+v %v", l, err)
	}
	if l, err := bridge.Lookup(ctx, nil, "", 0); err == nil || l != nil {
		t.Fatalf("missing scope: %+v %v", l, err)
	}
}

func TestConcurrentPendingPlanAndReject(t *testing.T) {
	f := review(t)
	ctx := context.Background()
	if l, err := bridge.Propose(ctx, f.Pool, f.Database, f.id, false); err != nil || l != nil {
		t.Fatalf("default proposal: %+v %v", l, err)
	}
	if l, err := bridge.Propose(ctx, f.Pool, f.Database+"_other", f.id, true); err == nil || l != nil {
		t.Fatalf("wrong database: %+v %v", l, err)
	}
	f.assertIdle(t, 0)
	type result struct {
		l   *bridge.Link
		err error
	}
	done := make(chan result, 4)
	for range 4 {
		go func() {
			l, err := bridge.Propose(ctx, f.Pool, f.Database, f.id, true)
			done <- result{l, err}
		}()
	}
	var id int64
	for range 4 {
		got := <-done
		if got.err != nil || got.l == nil || got.l.Status != "proposed" || got.l.PlanID <= 0 ||
			(id != 0 && id != got.l.PlanID) || got.l.Revision != f.revision || got.l.Recovery == "" {
			t.Fatalf("expected one pending plan: %+v %v", got.l, got.err)
		}
		id = got.l.PlanID
	}
	f.assertIdle(t, 1)
	if err := f.store.Reject(ctx, id, "write cost", 7); err != nil {
		t.Fatal(err)
	}
	l, err := bridge.Propose(ctx, f.Pool, f.Database, f.id, true)
	if err != nil || l == nil || l.PlanID != id || l.Status != "rejected" || l.Reason != "write cost" {
		t.Fatalf("reject was lost: %+v %v", l, err)
	}
	if _, err = f.store.Approve(ctx, id, l.PlanHash, 7); !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("rejected plan admitted: %v", err)
	}
	f.assertIdle(t, 1)
}

func TestApprovalPinsReviewProof(t *testing.T) {
	f := review(t)
	l := f.propose(t)
	ctx := context.Background()
	p, err := f.store.Get(ctx, l.PlanID)
	if err != nil || len(p.Steps) != 1 || p.PlanHash != l.PlanHash || p.Origin != cp.OriginGenerator {
		t.Fatalf("plan %+v %v", p, err)
	}
	step := p.Steps[0]
	_, err = cp.NewStore(f.Pool).Approve(ctx, p.ID, p.PlanHash, 7)
	if !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("disabled: %v", err)
	}
	if _, err = f.store.Approve(ctx, p.ID, l.Revision, 7); !errors.Is(err, cp.ErrStaleHash) {
		t.Fatalf("receipt hash accepted: %v", err)
	}
	resolver := cp.NewDBResolver(f.Pool, f.Pool)
	_, err = f.store.UpdateStep(ctx, p.ID, step, resolver)
	if !errors.Is(err, cp.ErrNotEditable) {
		t.Fatalf("edited bridge plan: %v", err)
	}
	if _, err = f.store.Create(ctx, p, resolver); !errors.Is(err, cp.ErrInvalid) {
		t.Fatalf("copied review origin: %v", err)
	}
	f.exec(t, "UPDATE sage.query_rollup_hourly SET exec_ms=exec_ms+1")
	if _, err = f.store.Approve(ctx, p.ID, p.PlanHash, 7); !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("stale measurements: %v", err)
	}
	f.assertIdle(t, 1)
}
