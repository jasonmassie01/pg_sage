package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

// Different sidecars do not share the process-local semaphore. A conflicting
// claim rolls back its approval and a delayed receipt cannot change a winner.
func TestChangeReceiptAcrossProcesses(t *testing.T) {
	f := newCardFixture(t)
	ctx := store.WithChangeOwner(t.Context())
	s := store.NewActionStore(f.pool)
	id, err := s.ProposeWithMetadata(ctx, nil, f.findingID, f.sql, "", "safe",
		store.ActionProposalMetadata{ActionType: "analyze_table", IdentityKey: "second:" + f.table})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Approve(ctx, f.queueID, 2)
	if err != nil {
		t.Fatal(err)
	}
	other := store.WithChangeOwner(t.Context())
	if _, err := s.Approve(other, id, 2); !errors.Is(err, store.ErrOtherChange) {
		t.Fatalf("second sidecar acquired queue %d: %v", id, err)
	}
	if q, err := s.GetByID(ctx, id); err != nil || q.Status != "pending" || q.DecidedBy != nil {
		t.Fatalf("second decision consumed: %+v %v", q, err)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	cause := &pgconn.PgError{Code: "42501", Message: "private fixture detail"}
	for range 2 {
		if _, err := f.exec.CompleteApproved(cancelled, *a, executor.ApprovedRun{}, cause); err != nil {
			t.Fatal(err)
		}
	}
	body, err := store.NewActionStore(f.pool).Change(t.Context(), f.queueID)
	q, qerr := s.GetByID(ctx, f.queueID)
	if err != nil || qerr != nil || body.Status != "failed" || body.Code != "no_access" ||
		!strings.Contains(body.Detail, "42501") || strings.Contains(body.Detail, "private") ||
		body.Finished == nil || q.AttemptCount != 1 {
		t.Fatalf("failure receipt %+v %+v %v %v", body, q, err, qerr)
	}
	if _, err := s.Approve(other, id, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteChange(other, id, 0, "", "indeterminate",
		errors.New("reply lost")); err != nil {
		t.Fatal(err)
	}
}

func TestChangeReceiptDetachedResultRetriesOnlyRecording(t *testing.T) {
	checkReceiptAfterLock(t, 11*time.Second)
}

func TestChangeReceiptSecondTransactionAfterRecordingTimeout(t *testing.T) {
	checkReceiptAfterLock(t, 40*time.Second)
}

func checkReceiptAfterLock(t *testing.T, duration time.Duration) {
	t.Helper()
	f := newCardFixture(t)
	if duration > 30*time.Second {
		p, err := fleet.OpenPools(t.Context(), f.pool, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		f.exec.WithPools(executor.Pools{Control: p.Control, Lease: p.Lease, Change: p.Change})
	}
	h := f.router(t, operatorUser())
	hash := f.cardHash(t)
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err = tx.Exec(t.Context(), "LOCK TABLE sage.action_log IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	code, b := cardCall(t, h, "POST", startURL(f), map[string]any{"card_hash": hash})
	if code != 202 || b["status"] != "executing" {
		t.Fatalf("pending receipt %d %v", code, b)
	}
	waitForBlockedWriter(t, f)
	// Cross the old request budget and, in the longer case, the first transaction budget.
	time.Sleep(duration)
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	awaitChange(t, f)
	var attempts int
	err = f.pool.QueryRow(t.Context(),
		"SELECT count(*) FROM sage.execution_attempt WHERE finding_id=$1", f.findingID).Scan(&attempts)
	if err != nil || attempts != 1 {
		t.Fatalf("attempts %d %v", attempts, err)
	}
}

func waitForBlockedWriter(t *testing.T, f *cardFixture) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
		var blocked bool
		if err := f.pool.QueryRow(t.Context(), `SELECT EXISTS(
 SELECT 1 FROM pg_locks WHERE relation='sage.action_log'::regclass
 AND mode='RowExclusiveLock' AND NOT granted)`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no result writer queued behind the lock")
}

// The queue belongs to one physical database. Proposals can have a fleet
// registration ID, or no registration ID. Both contend for the same slot.
func TestChangeReceiptPhysicalScopeAndSignal(t *testing.T) {
	f := newCardFixture(t)
	ctx := store.WithChangeOwner(t.Context())
	s := store.NewActionStore(f.pool)
	if _, err := s.Approve(ctx, f.queueID, 2); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.CompleteChange(ctx, f.queueID, 0, "", "indeterminate",
			errors.New("test")); err != nil {
			t.Error(err)
		}
	}()
	dbID := 7
	other := store.WithChangeOwner(t.Context())
	id, err := s.ProposeWithMetadata(other, &dbID, f.findingID, f.sql, "", "safe",
		store.ActionProposalMetadata{ActionType: "analyze_table", IdentityKey: "alias:" + f.table})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(other, id, 2); !errors.Is(err, store.ErrOtherChange) {
		t.Fatalf("fleet ID bypassed the physical database slot: %v", err)
	}
	// An inert signal fixture, never sent. Check that spoofing the action type
	// cannot let other DDL through and that an actual signal can take a decision.
	for _, tc := range []struct {
		sql, key string
		want     bool
	}{
		{f.sql, "spoof:", false}, {"SELECT pg_cancel_backend(2147483331);", "signal:", true},
	} {
		id, err = s.ProposeWithMetadata(other, nil, f.findingID, tc.sql, "", "safe",
			store.ActionProposalMetadata{ActionType: "cancel_backend", IdentityKey: tc.key + f.table})
		if err != nil {
			t.Fatal(err)
		}
		q, err := s.Approve(other, id, 2)
		if !tc.want && errors.Is(err, store.ErrOtherChange) {
			continue
		}
		if !tc.want || err != nil || q.Status != "approved" {
			t.Fatalf("claim %s: %+v %v", tc.key, q, err)
		}
		if err = s.CompleteChange(other, id, 0, "", "indeterminate", errors.New("test")); err != nil {
			t.Fatal(err)
		}
	}
}

// A missing executor cannot accept responsibility for a queued approval.
func TestChangeReceiptNoWorkerLeavesQuestionOpen(t *testing.T) {
	f := newCardFixture(t)
	s := store.NewActionStore(f.pool)
	body, refusal := approveAndRun(t.Context(), s, nil, f.queueID, 2)
	if refusal == nil || refusal.status != 409 || body != nil {
		t.Fatalf("without an executor got %v %+v", body, refusal)
	}
	if q, err := s.GetByID(t.Context(), f.queueID); err != nil ||
		q.Status != "pending" || q.DecidedBy != nil {
		t.Fatalf("without an executor approval consumed: %+v %v", q, err)
	}
}
