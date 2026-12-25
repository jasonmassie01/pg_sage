package executor

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// exec-binding-02: an operator approval from the queue whose run failed has
// been consumed: the queue row is failed and can never be re-approved. The
// executor cycle must not retry that row forever; it releases the
// recommendation so the analyzer proposes a fresh card for a new approval.
func TestRunOperatorApproval_FailedQueueDecisionReleasesRecommendation(t *testing.T) {
	f := newRecFixture(t, autovacuumProbe2, policy.VerdictExecute)
	queue := store.NewActionStore(f.pool)
	f.exec.WithActionStore(queue, "approval")
	var mu sync.Mutex
	var logs []string
	f.exec.logFn = func(_, format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	rec := f.propose(t)
	c, err := f.recs.FindForOperator(f.ctx, f.id, f.sql)
	if err != nil || c == nil || c.ID != rec.ID {
		t.Fatalf("proposal=%+v %v", c, err)
	}
	id, err := f.exec.proposeForApproval(f.ctx, int(f.id), f.f, c)
	if err != nil || id <= 0 {
		t.Fatalf("queue=%d err=%v", id, err)
	}
	approved, err := queue.Approve(f.ctx, id, 7)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	failApprovedRun(t, f, queue, *approved)
	before := policyDecisionCount(t, f)
	for cycle := 0; cycle < 2; cycle++ {
		for _, cand := range f.exec.actionableRecommendations(f.ctx) {
			if cand.ID == rec.ID {
				f.exec.processCandidate(f.ctx, cand, false)
			}
		}
	}
	got := f.get(t, rec.ID)
	if got.State != recommendation.StateSuperseded || !strings.Contains(got.Reason, "re-approve") {
		t.Fatalf("recommendation = %s (%q), want superseded for a re-approval",
			got.State, got.Reason)
	}
	if n := policyDecisionCount(t, f); n != before {
		t.Fatalf("policy decisions %d -> %d: the consumed approval was authorized again",
			before, n)
	}
	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	if strings.Contains(joined, "operator-approved recommendation") {
		t.Fatalf("the consumed approval was run again:\n%s", joined)
	}
	if f.probeApplied(t) || f.actionRows(t) != 0 {
		t.Fatal("the consumed approval ran")
	}
	res, err := f.recs.Propose(f.ctx, analyzer.RecommendationProposal(f.exec.databaseName, f.f))
	if err != nil || res.Outcome != recommendation.OutcomeCreated {
		t.Fatalf("fresh proposal: %+v, %v", res, err)
	}
}

// failApprovedRun runs the approved row against a drifted target, records
// the failure on the queue row as the approval surface does, restores the
// target and makes any retry backoff due.
func failApprovedRun(t *testing.T, f *recFixture, queue *store.ActionStore,
	approved store.QueuedAction) {
	t.Helper()
	table := pgx.Identifier{"public", f.table}.Sanitize()
	mustExecRec(t, f, "ALTER TABLE "+table+" SET (autovacuum_vacuum_scale_factor=0.25)")
	_, runErr := f.exec.RunApprovedAction(f.ctx, approved, 7)
	if runErr == nil {
		t.Fatal("drifted target ran")
	}
	if err := queue.MarkAttemptFailed(f.ctx, approved.ID, runErr.Error(), time.Hour); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	row, err := queue.GetByID(f.ctx, approved.ID)
	if err != nil || row.Status != "failed" {
		t.Fatalf("queue row = %+v, %v; want failed", row, err)
	}
	mustExecRec(t, f, "ALTER TABLE "+table+" RESET (autovacuum_vacuum_scale_factor)")
	mustExecRec(t, f, fmt.Sprintf(`UPDATE sage.recommendation
		SET next_attempt_at = now() - interval '1 minute'
		WHERE finding_id = %d AND state = 'failed'`, f.id))
}

func mustExecRec(t *testing.T, f *recFixture, sql string) {
	t.Helper()
	if _, err := f.pool.Exec(f.ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func policyDecisionCount(t *testing.T, f *recFixture) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM sage.decision`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An approved queue decision that expired before the cycle resumed it is
// consumed as well: it is released, not refused again every cycle.
func TestRunOperatorApproval_ExpiredQueueDecisionReleasesRecommendation(t *testing.T) {
	f := newRecFixture(t, autovacuumProbe2, policy.VerdictExecute)
	queue := store.NewActionStore(f.pool)
	f.exec.WithActionStore(queue, "approval")
	rec := f.propose(t)
	c, err := f.recs.FindForOperator(f.ctx, f.id, f.sql)
	if err != nil || c == nil {
		t.Fatalf("proposal=%+v %v", c, err)
	}
	id, err := f.exec.proposeForApproval(f.ctx, int(f.id), f.f, c)
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if _, err := queue.Approve(f.ctx, id, 7); err != nil {
		t.Fatalf("approve: %v", err)
	}
	mustExecRec(t, f, fmt.Sprintf(`UPDATE sage.action_queue
		SET expires_at = now() - interval '1 minute' WHERE id = %d`, id))
	before := policyDecisionCount(t, f)
	approved, err := f.recs.Get(f.ctx, rec.ID)
	if err != nil || approved.State != recommendation.StateApproved {
		t.Fatalf("recommendation = %+v, %v; want approved", approved, err)
	}
	c, err = f.recs.FindForOperator(f.ctx, f.id, f.sql)
	if err != nil || c == nil {
		t.Fatalf("candidate=%+v %v", c, err)
	}
	f.exec.processCandidate(f.ctx, *c, false)
	got := f.get(t, rec.ID)
	if got.State != recommendation.StateSuperseded || !strings.Contains(got.Reason, "expired") {
		t.Fatalf("recommendation = %s (%q), want superseded naming the expiry",
			got.State, got.Reason)
	}
	if n := policyDecisionCount(t, f); n != before || f.actionRows(t) != 0 {
		t.Fatalf("decisions %d -> %d, actions %d: the expired approval was run", before, n,
			f.actionRows(t))
	}
}
