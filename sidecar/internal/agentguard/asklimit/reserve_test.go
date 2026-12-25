package asklimit_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const newQuestion = `INSERT INTO sage.action_queue
 (principal_id,proposed_by,proposed_via,action_type,action_risk,proposed_sql)
 SELECT 'case-owner','mcp:owner','agent','analyze_table','safe','ANALYZE public.items'
 FROM generate_series(1,$1::int)`

func TestTwoArrivalsCannotTakeTheLastRequestSlot(t *testing.T) {
	pool := testdb.PinnedPool(t, testdb.CreateDatabase(t, "ask_race"))
	ctx := asklimit.Bind(t.Context(), "case-owner", "mcp:owner")
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, newQuestion, asklimit.Max-1); err != nil {
		t.Fatal(err)
	}
	reserve := func(tx pgx.Tx, n int) error {
		if n >= asklimit.Max {
			return asklimit.ErrFull
		}
		_, err := tx.Exec(ctx, newQuestion, 1)
		return err
	}
	out := make(chan error, 2)
	for range 2 {
		go func() { out <- asklimit.Reserve(ctx, pool, reserve) }()
	}
	a, b := <-out, <-out
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), asklimit.ErrFull) {
		t.Fatalf("expected one reservation and one refusal, got %v and %v", a, b)
	}
	if _, err := pool.Exec(ctx, `UPDATE sage.action_queue SET expires_at=now()
  WHERE id=(SELECT min(id) FROM sage.action_queue)`); err != nil {
		t.Fatal(err)
	}
	abort := errors.New("operator withdrew")
	err := asklimit.Reserve(ctx, pool, func(tx pgx.Tx, n int) error {
		if err := reserve(tx, n); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("slot release or cancellation failed: %v", err)
	}
	if err := asklimit.Reserve(ctx, pool, reserve); err != nil {
		t.Fatal(err)
	}
	var active int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM sage.action_queue WHERE expires_at>now()`).Scan(&active)
	if err != nil || active != asklimit.Max {
		t.Fatalf("active=%d err=%v", active, err)
	}
}

func TestRequestReservationRequiresACompleteOwnerAndTransaction(t *testing.T) {
	if n, err := asklimit.Count(t.Context(), nil); n != 0 || err == nil {
		t.Fatalf("unbound %d: %v", n, err)
	}
	pool := testdb.PinnedPool(t, testdb.CreateDatabase(t, "ask_no_tables"))
	ctx := asklimit.Bind(t.Context(), "owner", "actor")
	invoked := false
	apply := func(pgx.Tx, int) error { invoked = true; return nil }
	if err := asklimit.Reserve(ctx, pool, apply); err == nil ||
		!strings.Contains(err.Error(), "count waiting requests") || invoked {
		t.Fatalf("missing schema err=%v invoked=%v", err, invoked)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := asklimit.Reserve(canceled, pool, apply); !errors.Is(err, context.Canceled) || invoked {
		t.Fatalf("cancelled owner err=%v invoked=%v", err, invoked)
	}
}
