//go:build integration

package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Simulate a readiness check that saw pending, or a writer that saw approved,
// before the exact approval was retired. A pre-update check alone is unsafe.
func TestActionQueue_ClosedReceiptRejectsLateMarks(t *testing.T) {
	for _, status := range []string{"blocked", "indeterminate", "executed_but_unrecorded"} {
		for _, mark := range []string{"readiness", "failed", "executed"} {
			t.Run(status+"/"+mark, func(t *testing.T) {
				raceClosedMark(t, status, mark)
			})
		}
	}
}

func raceClosedMark(t *testing.T, status, mark string) {
	t.Helper()
	pool, ctx := requireDB(t)
	s := NewActionStore(pool)
	fid := insertActionFinding(t, pool, ctx, "late_"+status+"_"+mark)
	const sql = "ANALYZE public.queue_stop"
	id := proposeForTest(t, pool, s, fid, sql)
	logID := insertActionLogForTest(t, pool, fid, sql)
	if mark != "readiness" {
		q, err := s.Approve(ctx, id, 7)
		if err != nil || q.Status != "approved" {
			t.Fatalf("prepare stale mark: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var receipt string
	err = tx.QueryRow(ctx, `UPDATE sage.action_queue AS q SET status=$2, decided_by=7,
		decided_at=now(), reason='closed before stale write',
		verification_status=CASE WHEN $2='blocked' THEN 'not_started' ELSE $2 END,
		attempt_count=CASE WHEN $2='blocked' THEN 0 ELSE 1 END
		WHERE id=$1 RETURNING to_jsonb(q)::text`, id, status).Scan(&receipt)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- writeLateMark(ctx, s, mark, id, logID) }()
	waitForLateMark(t, ctx, s, int(tx.Conn().PgConn().PID()))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = <-done
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("action %d is %s", id, status)) {
		t.Errorf("need a refusal naming the closed queue item, got %v", err)
	}
	checkClosedReceipt(t, ctx, s, id, receipt)
}

func writeLateMark(ctx context.Context, s *ActionStore, mark string, id int, logID int64) error {
	switch mark {
	case "readiness":
		return s.MarkReadinessOutcome(ctx, id, "expired", "late readiness decision")
	case "failed":
		return s.MarkAttemptFailed(ctx, id, "late failure", time.Hour)
	case "executed":
		return s.MarkExecuted(ctx, id, logID, "verified")
	}
	return fmt.Errorf("unexpected mark %q", mark)
}

func waitForLateMark(t *testing.T, ctx context.Context, s *ActionStore, pid int) {
	t.Helper()
	for {
		var blocked bool
		err := s.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT FROM pg_stat_activity WHERE datname=current_database()
			AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		if err != nil {
			t.Fatalf("observe writer blocked by the receipt: %v", err)
		}
		if blocked {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func checkClosedReceipt(t *testing.T, ctx context.Context, s *ActionStore, id int, before string) {
	t.Helper()
	var after string
	err := s.pool.QueryRow(ctx, `SELECT to_jsonb(q)::text FROM sage.action_queue q
		WHERE id=$1`, id).Scan(&after)
	if err != nil || after != before {
		t.Fatalf("late writer changed the closed receipt for item %d: %v", id, err)
	}
}

func TestActionQueue_LateReadinessCannotReplaceApproval(t *testing.T) {
	pool, ctx := requireDB(t)
	s := NewActionStore(pool)
	fid := insertActionFinding(t, pool, ctx, "late_approval_readiness")
	id := proposeForTest(t, pool, s, fid, "ANALYZE public.queue_stop")
	q, err := s.Approve(ctx, id, 7)
	if err != nil || q.Status != "approved" {
		t.Fatalf("approve item before stale check: %v", err)
	}
	err = s.MarkReadinessOutcome(ctx, id, "blocked", "stale readiness")
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("action %d is approved", id)) {
		t.Fatalf("need an explicit refusal for the moved item, got %v", err)
	}
	after, err := s.GetByID(ctx, id)
	if err != nil || after.Status != "approved" || after.Reason != q.Reason ||
		after.DecidedBy == nil || *after.DecidedBy != 7 || after.DecidedAt == nil ||
		q.DecidedAt == nil || !q.DecidedAt.Equal(*after.DecidedAt) {
		t.Fatalf("readiness overwrote an approval: %v", err)
	}
	if err := s.MarkAttemptFailed(ctx, 0, "invalid", 0); err == nil ||
		err.Error() != "action 0 not found" {
		t.Fatalf("missing item returned %v", err)
	}
}
