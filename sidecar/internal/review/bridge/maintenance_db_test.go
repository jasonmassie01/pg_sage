package bridge_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

// Hold a real ANALYZE lock across the decision from a different backend.
// Approval is refused. A signed step can wait only while its receipt stays valid.
func TestPilotExplainsMaintenanceLock(t *testing.T) {
	for _, phase := range []string{"approval", "dispatch", "expiry", "identity", "evidence"} {
		t.Run(phase, func(t *testing.T) {
			f := review(t)
			l := f.propose(t)
			if phase != "approval" {
				f.approve(t, l)
			}
			ctx := t.Context()
			tx := holdMaintenance(t, f)
			if phase == "approval" {
				_, err := f.store.Approve(ctx, l.PlanID, l.PlanHash, 7)
				if !errors.Is(err, cp.ErrNotApprovable) ||
					!strings.Contains(err.Error(), "conflicting table locks") {
					t.Fatalf("want lock-specific approval refusal, got %v", err)
				}
				f.assertIdle(t, 1)
				return
			}
			now := time.Now()
			engine := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
			for range 2 {
				if err := engine.Tick(ctx); err != nil {
					t.Fatal(err)
				}
				assertBlockedByMaintenance(t, f, l.PlanID)
			}
			reason := changeHeldPlan(t, f, tx, phase)
			if err := engine.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			if reason == "" {
				f.assertAppliedOnce(t, l.PlanID)
				return
			}
			p, err := f.store.Get(ctx, l.PlanID)
			if err != nil || p.Status != cp.StatusVoided || p.Steps[0].Runtime.Attempt != 0 {
				t.Fatalf("stale approval survived maintenance: %+v %v", p, err)
			}
			assertVoidedBeforeStart(t, f, l.PlanID, reason)
		})
	}
}

func holdMaintenance(t *testing.T, f *fixture) pgx.Tx {
	t.Helper()
	ctx := t.Context()
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err = tx.Exec(ctx, "ANALYZE public.pilot_ops"); err != nil {
		t.Fatal(err)
	}
	var held bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks
 WHERE pid=pg_backend_pid() AND relation='public.pilot_ops'::regclass AND granted
 AND mode='ShareUpdateExclusiveLock')`).Scan(&held)
	if err != nil || !held {
		t.Fatalf("missing maintenance lock: %v %v", held, err)
	}
	return tx
}

func changeHeldPlan(t *testing.T, f *fixture, tx pgx.Tx, phase string) string {
	t.Helper()
	switch phase {
	case "expiry":
		f.exec(t, "UPDATE sage.review_proposal SET expires_at=now()")
		return "review_expired"
	case "evidence":
		f.exec(t, "UPDATE sage.findings SET status='resolved' WHERE category='query_regression'")
		return "review_stale"
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if phase == "identity" {
		f.exec(t, "DROP TABLE pilot_ops; CREATE TABLE pilot_ops(region text)")
		holdMaintenance(t, f)
		return "review_stale"
	}
	return ""
}

func assertBlockedByMaintenance(t *testing.T, f *fixture, id int64) {
	t.Helper()
	ctx := t.Context()
	p, err := f.store.Get(ctx, id)
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("lost plan %d: %v", id, err)
	}
	state := p.Steps[0].Runtime
	if p.Status != cp.StatusApproved || state.State != cp.StatePending || state.Attempt != 0 ||
		state.QueueID != nil || state.ActionLogID != nil {
		t.Fatalf("want an approved, never-started plan, got %v %+v", p.Status, state)
	}
	var untouched bool
	err = f.Pool.QueryRow(ctx, `SELECT to_regclass('public.pilot_ops_region') IS NULL
 AND EXISTS(SELECT FROM sage.plan_approval WHERE plan_id=$1 AND plan_hash=$2 AND voided_at IS NULL)
 AND NOT EXISTS(SELECT FROM sage.action_queue)
 AND NOT EXISTS(SELECT FROM sage.action_log)
 AND NOT EXISTS(SELECT FROM sage.execution_attempt)`, id, p.PlanHash).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("blocked execution left effects: %v %v", untouched, err)
	}
}

func assertVoidedBeforeStart(t *testing.T, f *fixture, id int64, reason string) {
	t.Helper()
	var actual string
	err := f.Pool.QueryRow(t.Context(), `SELECT detail->>'reason' FROM sage.plan_event
 WHERE plan_id=$1 AND kind='voided'`, id).Scan(&actual)
	if err != nil || actual != reason {
		t.Fatalf("want void reason %q, got %q %v", reason, actual, err)
	}
	f.assertIdle(t, 1)
}
