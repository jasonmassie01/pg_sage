package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/store"
)

// A separate acting role cannot count the observer's right to restore an index.
func TestIndexDropCheck_ActorNeedsCreate(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)",
		"REVOKE CREATE ON SCHEMA public FROM PUBLIC")
	cfg := f.pool.Config()
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE pg_read_all_data")
		return err
	}
	actor, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer actor.Close()
	f.e.WithActionPool(actor)
	id := f.finding(t, "duplicate_index", "idx_b", dropA)
	q := store.QueuedAction{FindingID: id, Status: "pending", ProposedSQL: dropStatement("idx_b")}
	err = f.e.CheckQueuedIndexDrop(t.Context(), q)
	var reason *IndexDropRefusal
	if !errors.As(err, &reason) || reason.Code() != "missing_privilege" {
		t.Fatalf("preflight = %v, want missing_privilege", err)
	}
	_, err = f.approve(t, id, "idx_b")
	assertDropRefused(t, f, err, "idx_b", "CREATE on schema `public`")
}

func TestIndexDropCheck_DamagedEvidenceCannotFallBack(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	for _, detail := range []string{
		`{"keep_index":"idx_a","keep_index_oid":4294967296}`,
		`{"keep_index":"idx_a","keep_index_oid":"bad"}`,
		`{"keep_index":"idx_a","keep_index_oid":1.9}`,
		`{"keep_index":42}`,
		`{"keep_index_oid":1}`,
	} {
		_, err := f.e.planIndexDrop(t.Context(), dropStatement("idx_b"),
			"duplicate_index", detailMap([]byte(detail)))
		if !errors.Is(err, ErrIndexDropRefused) || !strings.Contains(err.Error(), "copy") {
			t.Errorf("%s produced %v, want invalid copy evidence", detail, err)
		}
	}
	q := store.QueuedAction{FindingID: 3744, Status: "pending", ProposedSQL: dropStatement("idx_b")}
	if err := f.e.CheckQueuedIndexDrop(t.Context(), q); err == nil {
		t.Fatal("missing finding passed approval")
	}
}

func TestIndexDropCheck_NoNewTargetUnderOldName(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	var detail string
	if err := f.pool.QueryRow(t.Context(), `SELECT jsonb_build_object('keep_index','public.idx_a',
        'drop_index_oid','public.idx_b'::regclass::oid::bigint)::text`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	id := f.finding(t, "duplicate_index", "idx_b", detail)
	mustExec(t, f.pool, t.Context(), "DROP INDEX public.idx_b")
	mustExec(t, f.pool, t.Context(), "CREATE INDEX idx_b ON public.orders (status)")
	_, err := f.approve(t, id, "idx_b")
	assertDropRefused(t, f, err, "idx_b", "another index")
}
