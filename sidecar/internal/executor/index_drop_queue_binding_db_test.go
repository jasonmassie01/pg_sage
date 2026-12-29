package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

func unusedReviewFixture(t *testing.T) (twinFixture, analyzer.Finding, int) {
	t.Helper()
	f := newIndexDropFixture(t, "CREATE INDEX idx_b ON public.orders (status)")
	var detail string
	err := f.pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'drop_index_oid', 'public.idx_b'::regclass::oid::bigint,
		'table_oid', 'public.orders'::regclass::oid::bigint,
		'database_oid', d.oid::bigint)::text
		FROM pg_catalog.pg_database d WHERE d.datname = current_database()`).Scan(&detail)
	if err != nil {
		t.Fatal(err)
	}
	id := f.finding(t, "unused_index", "idx_b", detail)
	finding := analyzer.Finding{
		Category: "unused_index", Severity: "warning", ObjectType: "index",
		ObjectIdentifier: "public.idx_b", Title: "Unused index public.idx_b",
		Detail: detailMap([]byte(detail)), RecommendedSQL: dropStatement("idx_b"),
		RollbackSQL: indexDef(t, t.Context(), f.pool, "idx_b") + ";", ActionRisk: "safe",
	}
	return f, finding, id
}

// An agent request is checked before it has a stored queue ID or optional target digest.
func TestUnusedApprovalBindingFinding(t *testing.T) {
	f, finding, id := unusedReviewFixture(t)
	q := store.QueuedAction{FindingID: id, ProposedSQL: finding.RecommendedSQL, Status: "pending"}
	if err := f.e.CheckQueuedIndexDrop(t.Context(), q); err != nil || !f.has(t, "idx_b") {
		t.Fatalf("original pending request = %v, want a read-only admission", err)
	}
	for _, tc := range []struct {
		name, status    string
		acted, resolved bool
		sql             string
	}{
		{"closed", "resolved", false, false, q.ProposedSQL},
		{"acted", "open", true, false, q.ProposedSQL},
		{"resolved", "open", false, true, q.ProposedSQL},
		{"changed", "open", false, false, dropStatement("idx_a")},
		{"removed", "open", false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.pool.Exec(t.Context(), `UPDATE sage.findings SET status=$2,
				acted_on_at=CASE WHEN $3 THEN now() END,
				resolved_at=CASE WHEN $4 THEN now() END,
				recommended_sql=NULLIF($5::text,'') WHERE id=$1`,
				id, tc.status, tc.acted, tc.resolved, tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			err = f.e.CheckQueuedIndexDrop(t.Context(), q)
			var refusal *IndexDropRefusal
			if !errors.As(err, &refusal) || refusal.Code() != "content_changed" {
				t.Fatalf("stale question = %v, want content_changed before approval", err)
			}
			if !f.has(t, "idx_b") || f.lastOutcome(t) != "none" {
				t.Fatal("a queued check changed the index or wrote an action")
			}
		})
	}
}

// Shape changes do not require a new index OID. A fresh question must survive the old one.
func TestUnusedApprovalBindingDigest(t *testing.T) {
	f, finding, id := unusedReviewFixture(t)
	s := store.NewActionStore(f.pool)
	f.e.WithActionStore(s, "")
	ctx := t.Context()
	queue := func() store.QueuedAction {
		t.Helper()
		qid, err := f.e.proposeQueueItem(ctx, id, finding, nil)
		if err != nil {
			t.Fatal(err)
		}
		q, err := s.GetByID(ctx, qid)
		if err != nil || q.PreconditionHash == "" || q.FindingID != id {
			t.Fatalf("queued proposal missing original target: %+v, %v", q, err)
		}
		return *q
	}
	old := queue()
	mustExec(t, f.pool, ctx, "ALTER TABLE public.orders ADD COLUMN note text")
	fresh := queue()
	if old.PreconditionHash == fresh.PreconditionHash || old.ProposedSQL != fresh.ProposedSQL {
		t.Fatal("expected different table shapes under the same SQL")
	}
	if err := f.e.RecheckDropQuestions(ctx, id, old.ProposedSQL); err != nil {
		t.Fatal(err)
	}
	for qid, want := range map[int]string{old.ID: "superseded", fresh.ID: "pending"} {
		q, err := s.GetByID(ctx, qid)
		if err != nil || q.Status != want || q.DecidedBy != nil || q.ActionLogID != nil {
			t.Errorf("queue %d = %+v (%v), want %s without a decision or action", qid, q, err, want)
		}
	}
	if !f.has(t, "idx_b") || f.lastOutcome(t) != "none" {
		t.Fatal("rechecking a pending drop had a database effect")
	}
}

// Hold the physical index constant to isolate finding rotation from the live OID check.
// Only the evidence clock moves. The policy spy blocks before DDL and counts admissions.
func TestUnusedApprovalBindingCandidate(t *testing.T) {
	f, finding, id := unusedReviewFixture(t)
	ctx := t.Context()
	old := int64(id)
	mustExec(t, f.pool, ctx, "UPDATE sage.findings SET status='resolved', resolved_at=now()")
	var detail string
	if err := f.pool.QueryRow(ctx, `SELECT detail::text FROM sage.findings WHERE id=$1`, id).
		Scan(&detail); err != nil {
		t.Fatal(err)
	}
	current := int64(f.finding(t, "unused_index", "idx_b", detail))
	if old == current {
		t.Fatal("test requires distinct finding IDs")
	}
	f.e.unusedNow = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	candidate := func(fid *int64) *recommendation.Candidate {
		return &recommendation.Candidate{Recommendation: recommendation.Recommendation{
			FindingID: fid, Category: finding.Category, Target: finding.ObjectIdentifier,
		}}
	}
	for _, tc := range []struct {
		name string
		cand *recommendation.Candidate
		want int
	}{
		{"retired", candidate(&old), 0},
		{"missing ID", candidate(nil), 0},
		{"current", candidate(&current), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &countingGate{inner: fixedGate{verdict: policy.VerdictBlocked}}
			f.e.WithPolicyGate(g)
			f.e.processFinding(ctx, finding, false, tc.cand)
			if g.count() != tc.want || !f.has(t, "idx_b") || f.lastOutcome(t) != "none" {
				t.Fatalf("got %d decisions, want %d with no actions", g.count(), tc.want)
			}
		})
	}
}

// Two pending decisions use their own immutable digests even on simultaneous reads.
func TestUnusedApprovalBindingConcurrent(t *testing.T) {
	f, finding, id := unusedReviewFixture(t)
	ctx := t.Context()
	q := store.QueuedAction{FindingID: id, ProposedSQL: finding.RecommendedSQL, Status: "pending"}
	target, err := readIndexTarget(ctx, f.pool, q.ProposedSQL)
	if err != nil || target.ObjectOID == 0 {
		t.Fatalf("read target = %+v, %v", target, err)
	}
	q.PreconditionHash = target.digest()
	other := q
	target.ObjectOID++
	other.PreconditionHash = target.digest()
	good, stale := make(chan error, 1), make(chan error, 1)
	go func() { good <- f.e.CheckQueuedIndexDrop(ctx, q) }()
	go func() { stale <- f.e.CheckQueuedIndexDrop(ctx, other) }()
	admit, refuse := <-good, <-stale
	if admit != nil || !errors.Is(refuse, ErrIndexDropRefused) || !f.has(t, "idx_b") {
		t.Fatalf("current = %v, stale = %v, want only the stale proposal refused", admit, refuse)
	}
}

func TestUnusedApprovalBindingReadFailure(t *testing.T) {
	f, finding, id := unusedReviewFixture(t)
	q := store.QueuedAction{FindingID: id, ProposedSQL: finding.RecommendedSQL, Status: "pending"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := f.e.CheckQueuedIndexDrop(ctx, q)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrIndexDropRefused) {
		t.Fatalf("cancelled read = %v, want a retryable read failure", err)
	}
	if !f.has(t, "idx_b") || f.lastOutcome(t) != "none" {
		t.Fatal("failed catalog read had a database effect")
	}
}
