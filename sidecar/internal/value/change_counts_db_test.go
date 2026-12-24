package value

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Exercise both custom and generic plans. A plan for a small time slice
// cannot stand in for one that must read every retained action.
func TestChangeCountsReadDenseLedgerWithoutHeapScans(t *testing.T) {
	ctx := t.Context()
	pool := newLedgerSource(t, "count_dense").Pool
	day := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err := pool.Exec(ctx, `WITH actions AS (
  INSERT INTO sage.action_log(executed_at, action_type, sql_executed, outcome, approved_by)
  SELECT $1::timestamptz + g * interval '1 second', 'vacuum', 'VACUUM public.orders',
   'success', CASE WHEN g % 2 = 1 THEN 7 END
  FROM generate_series(1,20000) g RETURNING id, approved_by)
  INSERT INTO sage.action_outcome(action_log_id,action_class,predicted,prediction_method,verdict)
  SELECT id,'vacuum','{}','none',CASE WHEN approved_by IS NULL THEN 'neutral' ELSE 'improved' END
  FROM actions`, day)
	if err != nil {
		t.Fatal(err)
	}
	for _, relation := range []string{"sage.action_log", "sage.action_outcome"} {
		if err := testdb.VacuumAllVisible(ctx, pool, relation, 60*time.Second); err != nil {
			t.Fatalf("make %s visible: %v", relation, err)
		}
	}
	since := day.Add(10000 * time.Second)
	window := Filter{Since: since, Until: since.Add(3 * time.Second)}
	checkDenseCounts(t, pool, window, "force_custom_plan")
	checkDenseCounts(t, pool, window, "force_generic_plan")
}

func checkDenseCounts(t *testing.T, pool *pgxpool.Pool, window Filter, mode string) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('plan_cache_mode',$1,true)`, mode); err != nil {
		t.Fatal(err)
	}
	beforeLog := ledgerScans(t, tx, "sage.action_log")
	beforeVerdict := ledgerScans(t, tx, "sage.action_outcome")
	full := ChangeCount{Done: 20000, Helped: 10000, Neutral: 10000, Person: 10000, Automatic: 10000}
	wantChangeCounts(t, tx, Filter{}, full)
	for table, prev := range map[string]testdb.XactScans{
		"sage.action_log": beforeLog, "sage.action_outcome": beforeVerdict,
	} {
		scans := ledgerScans(t, tx, table).Minus(prev)
		if scans.Seq != 0 || scans.IndexFetch != 0 {
			t.Fatalf("%s: all-visible %s read %+v, want only covering indexes", mode, table, scans)
		}
	}
	part := ChangeCount{Done: 3, Helped: 1, Neutral: 2, Person: 1, Automatic: 2}
	wantChangeCounts(t, tx, window, part)
	wantChangeCounts(t, tx, Filter{Since: window.Until, Until: window.Since}, ChangeCount{})
}

func ledgerScans(t *testing.T, tx pgx.Tx, table string) testdb.XactScans {
	t.Helper()
	got, err := testdb.XactScansOf(t.Context(), tx, table)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func wantChangeCounts(t *testing.T, q querier, f Filter, want ChangeCount) {
	t.Helper()
	got, err := readChanges(t.Context(), q, f)
	if err != nil || got == nil || *got != (ChangePeriods{Total: want}) {
		t.Fatalf("historic changes for %+v: got %+v, %v, want %+v and no current work",
			f, got, err, want)
	}
}

// Older actions can be measured after the end of a selected period. Read
// the action and verdict together under the caller's PostgreSQL snapshot.
func TestChangeCountsFollowLateReclassificationAndRetention(t *testing.T) {
	pool := newLedgerSource(t, "count_reclass").Pool
	ctx := t.Context()
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	window := Filter{Since: old, Until: old.Add(time.Hour)}
	_, err := pool.Exec(ctx, `WITH actions AS (
  INSERT INTO sage.action_log(executed_at,action_type,sql_executed,outcome,approved_by)
  SELECT $1,'vacuum','VACUUM public.orders',status,0
  FROM unnest(ARRAY['failed','pending','partial','unknown','success']) status
  RETURNING id,outcome)
  INSERT INTO sage.action_outcome(action_log_id,action_class,predicted,prediction_method,verdict)
  SELECT id,'vacuum','{}','none',CASE WHEN outcome='success' THEN 'pending' ELSE 'improved' END
  FROM actions`, old)
	if err != nil {
		t.Fatal(err)
	}
	base := ChangeCount{Done: 1, Automatic: 1}
	wantChangeCounts(t, pool, window, base)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	wantChangeCounts(t, tx, Filter{}, base)
	for _, verdict := range []string{"improved", "neutral", "regressed", "improved"} {
		reviseVerdict(t, tx, window, verdict, base)
	}
	// A second connection must not see the uncommitted improvement.
	assertUncommittedHidden(t, pool, base)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	wantChangeCounts(t, pool, Filter{}, base)
	checkChangeRemoval(t, pool, window)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	got, err := readChanges(cancelled, pool, Filter{})
	if got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ledger read = %+v, %v", got, err)
	}
}

func assertUncommittedHidden(t *testing.T, pool *pgxpool.Pool, base ChangeCount) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := readChanges(ctx, pool, Filter{})
	if err != nil || got == nil || *got != (ChangePeriods{Total: base}) {
		t.Fatalf("uncommitted outcome visible or blocked: %+v, %v", got, err)
	}
}

func reviseVerdict(t *testing.T, tx pgx.Tx, window Filter, verdict string, want ChangeCount) {
	t.Helper()
	tag, err := tx.Exec(t.Context(), `UPDATE sage.action_outcome o SET verdict=$1,decided_at=now()
 FROM sage.action_log l WHERE l.id=o.action_log_id AND l.outcome='success'`, verdict)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change verdict: %v, %v", tag, err)
	}
	switch verdict {
	case "improved":
		want.Helped = 1
	case "neutral":
		want.Neutral = 1
	}
	wantChangeCounts(t, tx, window, want)
	wantChangeCounts(t, tx, Filter{}, want)
}

func checkChangeRemoval(t *testing.T, pool *pgxpool.Pool, window Filter) {
	t.Helper()
	ctx := t.Context()
	_, err := pool.Exec(ctx, `UPDATE sage.action_outcome SET verdict='improved',decided_at=now()`)
	if err != nil {
		t.Fatal(err)
	}
	wantChangeCounts(t, pool, Filter{}, ChangeCount{Done: 1, Automatic: 1, Helped: 1})
	if _, err := pool.Exec(ctx, `UPDATE sage.action_log SET outcome='rolled_back',approved_by=2
 WHERE outcome='success'`); err != nil {
		t.Fatal(err)
	}
	wantChangeCounts(t, pool, window, ChangeCount{Done: 1, Person: 1, Undone: 1})
	_, err = pool.Exec(ctx, `DELETE FROM sage.action_log WHERE executed_at < $1`, window.Until)
	if err != nil {
		t.Fatal(err)
	}
	wantChangeCounts(t, pool, Filter{}, ChangeCount{})
}
