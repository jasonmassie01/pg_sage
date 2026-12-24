package changeplan

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/store"
)

func priorRefusalText(finding int) string {
	return fmt.Sprintf("This step did not run. Reconcile the earlier attempt for finding %d, "+
		"then cancel this plan.", finding)
}

// The executor sees a real open intent with the same database and finding key.
// Capture the complete row so even an accidental change to evidence is visible.
func seedPriorAttempt(t *testing.T, r *realPlan, step Step, state string) string {
	t.Helper()
	var snapshot string
	err := r.pool.QueryRow(r.ctx, `INSERT INTO sage.execution_attempt AS a
		(database_name, finding_id, content_hash, idempotency_key, operation,
		 inverse, pre_state, state, started_at)
		VALUES (current_database(), $1, 'prior-content', $2, $3, $4,
		        '{"observed":"original"}', $5, now()-interval '3 hours')
		RETURNING to_jsonb(a)::text`, *step.FindingID, fmt.Sprintf("finding:%d", *step.FindingID),
		step.ProposedSQL, step.RollbackSQL, state).Scan(&snapshot)
	if err != nil || snapshot == "" {
		t.Fatalf("seed the open attempt: %v", err)
	}
	return snapshot
}

func TestPlanEarlierAttemptRealExecutor(t *testing.T) {
	for i, state := range []string{"indeterminate", "executed_but_unrecorded"} {
		t.Run(state, func(t *testing.T) {
			r := newRealPlanOn(t, fmt.Sprintf("plan_prior_%d", i))
			p := r.fixture(t)
			older := seedPriorAttempt(t, r, p.Steps[0], state)
			r.tick(t)
			got := mustGet(t, r.store, p.ID)
			item := assertPriorRefusal(t, r, got, 0, older)
			assertNoQueueReplay(t, r.ctx, r.engine.actions, item)
			if _, err := r.exec.RunApprovedAction(r.ctx, item, 7); !errors.Is(err, ErrNotEngineRun) {
				t.Fatalf("outside run of blocked item = %v", err)
			}
			if err := r.store.Resume(r.ctx, p.ID, p.PlanHash, 7); !errors.Is(err, ErrNotResumable) {
				t.Fatalf("an unresolved plan resumed: %v", err)
			}
			if rep, err := r.engine.Resume(r.ctx); err != nil || rep != (ResumeReport{}) {
				t.Fatalf("engine replay = %+v, %v", rep, err)
			}
			for range 3 {
				r.tick(t)
			}
			got = mustGet(t, r.store, p.ID)
			assertPriorRefusal(t, r, got, 0, older)
			if got.Steps[1].Runtime.State != StatePending || got.Steps[1].Runtime.QueueID != nil ||
				r.indexValid(t, "idx_plan_a") || r.indexValid(t, "idx_plan_b") {
				t.Fatal("a blocked or dependent stage ran")
			}
			if err := r.store.Cancel(r.ctx, p.ID, "reconcile earlier work", 7); err != nil {
				t.Fatal(err)
			}
			if mustGet(t, r.store, p.ID).Status != StatusCancelled {
				t.Fatal("operator cancellation was lost")
			}
			assertEarlierRow(t, r, p.Steps[0], older)
		})
	}
}

func assertEarlierRow(t *testing.T, r *realPlan, s Step, snapshot string) {
	t.Helper()
	var rows, logs int
	var current string
	err := r.pool.QueryRow(r.ctx, `SELECT count(*), COALESCE(max(to_jsonb(a)::text),''),
		(SELECT count(*) FROM sage.action_log WHERE finding_id=$1)
		FROM sage.execution_attempt a WHERE finding_id=$1`, *s.FindingID).
		Scan(&rows, &current, &logs)
	if err != nil || rows != 1 || logs != 0 || current != snapshot {
		t.Fatalf("earlier evidence changed or another attempt ran: rows=%d logs=%d %v",
			rows, logs, err)
	}
}

func assertPriorRefusal(t *testing.T, r *realPlan, p Plan, i int, older string) store.QueuedAction {
	t.Helper()
	s := p.Steps[i]
	rt := s.Runtime
	want := priorRefusalText(int(*s.FindingID))
	if p.Status != StatusHalted || rt.State != StateHalted || rt.QueueID == nil ||
		rt.StateReason != ReasonInterruptedUnknown+": "+want || rt.ActionLogID != nil ||
		rt.ExecutedAt != nil || rt.Verdict != "" || rt.VerdictAt != nil {
		t.Fatalf("need a non-resumable pre-execution refusal, got %s %+v", p.Status, rt)
	}
	q, err := r.engine.actions.GetByID(r.ctx, int(*rt.QueueID))
	if err != nil || q.Status != "blocked" || q.VerificationStatus != "not_started" ||
		q.FindingID != int(*s.FindingID) || q.IdentityKey != PlanStepKey(p.ID, s.ID) ||
		q.DecidedBy == nil || *q.DecidedBy != 7 || q.DecidedAt == nil ||
		q.AttemptCount != 0 || q.LastAttemptAt != nil || q.ActionLogID != nil || q.Reason != want {
		t.Fatalf("expected the approved item retired with no attempt: %+v %v", q, err)
	}
	assertEarlierRow(t, r, s, older)
	assertStopEvents(t, r.ctx, r.store, p, s, "earlier_attempt_unresolved")
	return *q
}

func assertStopEvents(t *testing.T, ctx context.Context, st *Store, p Plan, s Step, status string) {
	t.Helper()
	events, err := st.Events(ctx, p.ID)
	if err != nil || countKind(events, EventHalted) != 1 {
		t.Fatalf("expected a single halt event: %v", err)
	}
	seen := 0
	for _, event := range events {
		d := event.Detail
		if event.Kind != EventHalted && (event.StepID == nil || *event.StepID != s.ID ||
			event.Kind != EventVerdict || d["to"] != "halted") {
			continue
		}
		seen++
		executed, present := d["executed"]
		prior := status == "earlier_attempt_unresolved"
		if d["execution_status"] != status || d["reason"] != s.Runtime.StateReason ||
			present != prior || (prior && executed != false) || d["action_log_id"] != nil {
			t.Fatalf("unexpected %s execution receipt: %+v", event.Kind, d)
		}
	}
	if seen != 2 {
		t.Fatalf("expected one step verdict and one plan halt, got %d", seen)
	}
	if err := st.Verify(ctx, p.ID); err != nil {
		t.Fatalf("event chain after halt: %v", err)
	}
}

func assertNoQueueReplay(t *testing.T, ctx context.Context, as *store.ActionStore,
	q store.QueuedAction) {
	t.Helper()
	pending, err := as.ListPendingByFinding(ctx, q.FindingID)
	if err != nil || len(pending) != 0 {
		t.Fatalf("queue refresh offered %d actions: %v", len(pending), err)
	}
	if item, err := as.Approve(ctx, q.ID, 7); !errors.Is(err, pgx.ErrNoRows) || item != nil {
		t.Fatalf("second approval returned %+v, %v", item, err)
	}
	item, err := as.Schedule(ctx, q.ID, 7, q.ProposedSQL, time.Now().Add(time.Hour), nil)
	if !errors.Is(err, store.ErrNotSchedulable) || item != nil {
		t.Fatalf("schedule of halted item returned %+v, %v", item, err)
	}
	history, err := as.ListLedgerByFinding(ctx, q.FindingID)
	if err != nil || len(history) != 1 || !reflect.DeepEqual(history[0], q) {
		t.Fatalf("readback changed the receipt: %v", err)
	}
}

func TestPlanEarlierAttemptPreservesKeptStep(t *testing.T) {
	r := newRealPlanOn(t, "prior_kept")
	p := r.fixture(t)
	older := seedPriorAttempt(t, r, p.Steps[1], "indeterminate")
	r.tick(t)
	r.tick(t)
	id := r.judge(t, p.ID, "improved")
	r.tick(t)
	kept := mustGet(t, r.store, p.ID).Steps[0].Runtime
	if kept.State != StateKept || kept.ActionLogID == nil || *kept.ActionLogID != id ||
		kept.QueueID == nil || kept.Verdict != "improved" {
		t.Fatalf("the prerequisite did not finish successfully: %+v", kept)
	}
	before, err := r.engine.actions.GetByID(r.ctx, int(*kept.QueueID))
	if err != nil || before.Status != "executed" || before.ActionLogID == nil ||
		*before.ActionLogID != id || strings.TrimSpace(before.VerificationStatus) == "" {
		t.Fatalf("first step lacks the executed receipt: %v", err)
	}
	for range 3 {
		r.tick(t)
	}
	got := mustGet(t, r.store, p.ID)
	assertPriorRefusal(t, r, got, 1, older)
	after, err := r.engine.actions.GetByID(r.ctx, int(*kept.QueueID))
	if err != nil || !reflect.DeepEqual(before, after) ||
		!reflect.DeepEqual(got.Steps[0].Runtime, kept) ||
		!r.indexValid(t, "idx_plan_a") || r.indexValid(t, "idx_plan_b") {
		t.Fatalf("an earlier result changed or the blocked index ran: %v", err)
	}
}
