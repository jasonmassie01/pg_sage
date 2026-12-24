package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/recommendation"
)

// Overlapping live decisions and the signal lock use the API and approvalcard
// fixtures. Here the decisive input is the first proposal read in the context.
func TestApprovalRejectPreservesFirstRead(t *testing.T) {
	pool, ctx := recStorePool(t)
	as := NewActionStore(pool)
	id := queueForCard(t, ctx, pool, "ANALYZE public.same_statement")
	orig, err := as.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	bound := WithExpectedProposal(ctx, orig.ProposalRef())
	_, err = pool.Exec(ctx, `UPDATE sage.action_queue SET precondition_hash = 'revised'
		WHERE id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	now, err := as.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	verify := func(QueuedAction) error {
		t.Error("stale context reached evidence check")
		return nil
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return RejectReviewedTx(bound, tx, now.ProposalRef(), 3, "stale", verify)
	})
	if !errors.Is(err, recommendation.ErrRevised) {
		t.Fatalf("a later read replaced the earlier one, err %v", err)
	}
	refused := errors.New("evidence unavailable")
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return RejectReviewedTx(ctx, tx, now.ProposalRef(), 3, "incomplete",
			func(QueuedAction) error { return refused })
	})
	if !errors.Is(err, refused) {
		t.Fatalf("lost evidence error, got %v", err)
	}
	q, err := as.GetByID(ctx, id)
	if err != nil || q.Status != "pending" || q.DecidedAt != nil || q.DecidedBy != nil ||
		q.Reason != "" || q.ProposalRef() != now.ProposalRef() {
		t.Fatalf("rejection mutated a replacement proposal, err %v", err)
	}
}

func TestApprovalRejectMissingInputs(t *testing.T) {
	ref := QueuedAction{ID: 1, FindingID: 2}.ProposalRef()
	verify := func(QueuedAction) error {
		t.Error("unexpected evidence read")
		return nil
	}
	if err := RejectReviewedTx(t.Context(), nil, ref, 1, "decline", nil); !errors.Is(err,
		recommendation.ErrRevised) {
		t.Fatalf("missing verifier returned %v", err)
	}
	if err := RejectReviewedTx(t.Context(), nil, ref, 1, "decline", verify); !errors.Is(err,
		pgx.ErrTxClosed) {
		t.Fatalf("missing transaction returned %v", err)
	}
}

func TestApprovalRejectOnlyCurrentProposalOnce(t *testing.T) {
	pool, ctx := recStorePool(t)
	as := NewActionStore(pool)
	id := queueForCard(t, ctx, pool, "ANALYZE public.reviewed")
	a, err := as.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	verify := func(q QueuedAction) error {
		calls++
		if q.Status != "pending" || q.ProposalRef() != a.ProposalRef() {
			t.Errorf("wrong proposal sent to verifier for %d", id)
		}
		return nil
	}
	decide := func(ref ProposalRef, actor int) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return RejectReviewedTx(ctx, tx, ref, actor, "keep current settings", verify)
		})
	}
	other := a.ProposalRef()
	other.DatabaseID++
	if err := decide(other, 4); !errors.Is(err, recommendation.ErrRevised) || calls != 0 {
		t.Fatalf("cross-database attempt reached verifier %d times, err %v", calls, err)
	}
	if err := decide(a.ProposalRef(), 3); err != nil || calls != 1 {
		t.Fatalf("expected one verified decision, calls %d, err %v", calls, err)
	}
	if err := decide(a.ProposalRef(), 4); !errors.Is(err, ErrNotPending) || calls != 1 {
		t.Fatalf("replay should fail before verifying, calls %d, err %v", calls, err)
	}
	q, err := as.GetByID(ctx, id)
	if err != nil || q.Status != "rejected" || q.DecidedBy == nil || *q.DecidedBy != 3 ||
		q.DecidedAt == nil || q.Reason != "keep current settings" || q.ProposalRef() != a.ProposalRef() {
		t.Fatalf("lost original decision for %d, err %v", id, err)
	}
}

func TestApprovalRejectExpiredAtUpdate(t *testing.T) {
	pool, ctx := recStorePool(t)
	as := NewActionStore(pool)
	id := queueForCard(t, ctx, pool, "ANALYZE public.expired")
	_, err := pool.Exec(ctx, `UPDATE sage.action_queue SET expires_at = clock_timestamp()
		WHERE id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	a, err := as.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	verified := false
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return RejectReviewedTx(ctx, tx, a.ProposalRef(), 3, "late", func(q QueuedAction) error {
			verified = q.ProposalRef() == a.ProposalRef()
			return nil
		})
	})
	if !errors.Is(err, ErrNotPending) || !verified {
		t.Fatalf("expected refusal at update after verification, verified %t, err %v", verified, err)
	}
	q, err := as.GetByID(ctx, id)
	if err != nil || q.Status != "pending" || q.DecidedAt != nil || q.DecidedBy != nil ||
		q.Reason != "" || q.ProposalRef() != a.ProposalRef() {
		t.Fatalf("rejection mutated an expired proposal, err %v", err)
	}
}

func TestApprovalRejectLostTransaction(t *testing.T) {
	pool, ctx := recStorePool(t)
	as := NewActionStore(pool)
	id := queueForCard(t, ctx, pool, "ANALYZE public.closed_tx")
	a, err := as.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	calls := 0
	verify := func(q QueuedAction) error {
		calls++
		if q.ID != id {
			t.Errorf("expected %d, verified %d", id, q.ID)
		}
		return tx.Rollback(ctx)
	}
	for _, phase := range []string{"write", "lock"} {
		err = RejectReviewedTx(ctx, tx, a.ProposalRef(), 3, "failed", verify)
		if !errors.Is(err, pgx.ErrTxClosed) || calls != 1 {
			t.Fatalf("%s lost transaction, calls %d, err %v", phase, calls, err)
		}
	}
	q, err := as.GetByID(ctx, id)
	if err != nil || q.Status != "pending" || q.DecidedAt != nil || q.DecidedBy != nil ||
		q.Reason != "" || q.ProposalRef() != a.ProposalRef() {
		t.Fatalf("failed decision changed queue row, err %v", err)
	}
}
