package approvalcard

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// The signal remains a proposal. No backend signal is sent by this test.
func TestApprovalRejectLocksSignalUntilCommit(t *testing.T) {
	pool, ctx := livePool(t)
	item, _ := queueSRECancel(t, ctx, pool, time.Hour)
	card, err := Loader{Pool: pool, Database: "orders"}.Card(ctx, item.QueueID)
	if err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := RejectTx(ctx, tx, card, 7, "operator declined"); err != nil {
			return err
		}
		_, err := pool.Exec(ctx, `SELECT id FROM sage.findings
			WHERE id = $1 FOR UPDATE NOWAIT`, item.FindingID)
		var e *pgconn.PgError
		if !errors.As(err, &e) || e.Code != "55P03" {
			t.Errorf("signal target editable before commit, expected lock conflict, got %v", err)
		}
		q, err := store.NewActionStore(pool).GetByID(ctx, item.QueueID)
		if err != nil || q.Status != "pending" || q.DecidedBy != nil {
			t.Errorf("decision visible before commit, err %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	q, err := store.NewActionStore(pool).GetByID(ctx, item.QueueID)
	if err != nil || q.Status != "rejected" || q.DecidedBy == nil || *q.DecidedBy != 7 ||
		q.Reason != "operator declined" {
		t.Fatalf("rejection missing after commit, err %v", err)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return RejectTx(ctx, tx, card, 8, "again")
	})
	if !errors.Is(err, store.ErrNotPending) {
		t.Fatalf("replayed signal decision returned %v", err)
	}
}

func TestApprovalRejectInvalidReference(t *testing.T) {
	for _, card := range []Card{
		{},
		{QueueID: 1, Status: "pending", Reference: store.ProposalRef{QueueID: 1}},
		{QueueID: 2, Status: "pending", CardHash: "other", Reference: store.ProposalRef{QueueID: 1}},
		{QueueID: 1, Status: "approved", CardHash: "past", Reference: store.ProposalRef{QueueID: 1}},
	} {
		if err := RejectTx(t.Context(), nil, card, 7, "declined"); !errors.Is(err,
			recommendation.ErrRevised) {
			t.Fatalf("invalid or missing review reached storage, err %v", err)
		}
	}
}
