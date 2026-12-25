package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Each connection points to the same disposable PostgreSQL database. The
// progress row must stay with one worker through cancellation and reconnection.
func TestChangeReceiptOwnershipAcrossRestart(t *testing.T) {
	ctx, db := t.Context(), newLifecyclePool(t)
	s := NewActionStore(db)
	id := queueForCard(t, ctx, db, "ANALYZE public.orders")
	other := queueForCard(t, ctx, db, "ANALYZE public.items")
	old := WithChangeOwner(ctx)
	if _, err := s.Approve(old, id, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(WithChangeOwner(ctx), other, 1); !errors.Is(err, ErrOtherChange) {
		t.Fatalf("second claim: %v", err)
	}
	checkReclaimedReceipt(t, s, old, id)
	if _, err := s.Approve(WithChangeOwner(ctx), other, 1); err != nil {
		t.Fatal(err)
	}
}

func checkReclaimedReceipt(t *testing.T, s *ActionStore, old context.Context, id int) {
	t.Helper()
	ctx, db := t.Context(), s.pool
	step, err := s.Change(ctx, id)
	if err != nil || step.Status != "approved" || step.Started == nil || step.Finished != nil {
		t.Fatalf("start: %+v %v", step, err)
	}
	if err := s.ChangeHeartbeat(old, id); err != nil {
		t.Fatal(err)
	}
	next := WithChangeOwner(ctx)
	var beat time.Time
	err = db.QueryRow(ctx, `UPDATE sage.action_queue SET heartbeat_at=now()-interval '1 hour'
 WHERE id=$1 RETURNING heartbeat_at`, id).Scan(&beat)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ChangeHeartbeat(next, id); err != nil {
		t.Fatal(err)
	}
	won, err := s.ReclaimChange(next, id, beat.Add(time.Second), ChangeOwner(old))
	if won || err != nil {
		t.Fatalf("stale reading got claim: %v %v", won, err)
	}
	if won, err := s.ReclaimChange(next, id, beat, ChangeOwner(old)); !won || err != nil {
		t.Fatalf("new owner lost: %v %v", won, err)
	}
	if err = s.CompleteChange(old, id, 0, "", "indeterminate", nil); err == nil {
		t.Fatal("replaced owner changed outcome")
	}
	for range 2 {
		if err = s.CompleteChange(next, id, 0, "", "indeterminate", nil); err != nil {
			t.Fatal(err)
		}
	}
	step, err = s.Change(ctx, id)
	if err != nil || step.Status != "indeterminate" || step.Finished == nil || step.ActionID != nil ||
		step.Code != "indeterminate" || step.Detail == "" {
		t.Fatalf("lost uncertainty: %+v %v", step, err)
	}
}

func TestChangeCompletionRequiresEvidenceAndTheSameReceipt(t *testing.T) {
	ctx, db := t.Context(), newLifecyclePool(t)
	s := NewActionStore(db)
	worker := WithChangeOwner(ctx)
	id := queueForCard(t, ctx, db, "ANALYZE public.goods")
	if _, err := s.Approve(worker, id, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteChange(ctx, id, 1, "pending", "", nil); err == nil {
		t.Fatal("missing owner could complete")
	}
	if err := s.CompleteChange(worker, id, 0, "pending", "", nil); err == nil {
		t.Fatal("missing log looked like success")
	}
	var logID int64
	err := db.QueryRow(ctx, `INSERT INTO sage.action_log(action_type,sql_executed,outcome)
 VALUES('analyze','ANALYZE public.goods','success') RETURNING id`).Scan(&logID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteChange(worker, id, logID, "", "", nil); err != nil {
		t.Fatal(err)
	}
	p, err := s.Change(ctx, id)
	if err != nil || p.Status != "executed" || p.ActionID == nil || *p.ActionID != logID ||
		p.Verification != "pending" || p.Finished == nil || p.Outcome != "success" {
		t.Fatal(p, err)
	}
	if err = s.CompleteChange(worker, id, logID+1, "pending", "", nil); err == nil {
		t.Fatal("alternate receipt accepted")
	}
	if _, err = s.Change(ctx, -1); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestWorkerFailureCarriesActionableStateAndNoRawSQL(t *testing.T) {
	ctx, db := t.Context(), newLifecyclePool(t)
	worker := WithChangeOwner(ctx)
	s := NewActionStore(db)
	for state, want := range map[string]string{"42501": "no_access", "55P03": "lock_timeout",
		"57014": "cancelled", "42601": "failed"} {
		const secret = "fixture-only relation details"
		cause := &pgconn.PgError{Code: state, Message: secret, Detail: secret}
		id := queueForCard(t, ctx, db, "ANALYZE public.orders"+state)
		if _, err := s.Approve(worker, id, 1); err != nil {
			t.Fatal(err)
		}
		if err := s.CompleteChange(worker, id, 0, "", "", cause); err != nil {
			t.Fatal(err)
		}
		p, err := s.Change(ctx, id)
		if err != nil || p.Status != "failed" || p.Verification != "failed" || p.Code != want ||
			p.Detail == "" || strings.Contains(p.Detail, secret) || strings.Contains(ChangeFailureReason(cause), secret) {
			t.Fatalf("%s: %+v %v", state, p, err)
		}
	}
}
