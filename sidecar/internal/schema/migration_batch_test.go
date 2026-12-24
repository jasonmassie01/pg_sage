package schema

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// One advisory-locked session executes steps serially.
type stepBatchRecorder struct {
	bootstrapDB
	calls   []string
	args    [][]any
	failAt  int
	failure error
}

func (r *stepBatchRecorder) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.calls = append(r.calls, sql)
	r.args = append(r.args, args)
	if len(r.calls) == r.failAt {
		return pgconn.CommandTag{}, r.failure
	}
	return pgconn.CommandTag{}, nil
}

func TestStepBatchParameterAndFailures(t *testing.T) {
	sql := "DO $$ BEGIN RAISE NOTICE 'private'; END $$"
	for _, failAt := range []int{0, 1, 2} {
		rec := &stepBatchRecorder{failAt: failAt, failure: errors.New("permission denied")}
		err := execStepBatch(context.Background(), rec, []string{sql})
		if failAt > 0 && (!errors.Is(err, rec.failure) || len(rec.calls) != failAt) {
			t.Fatalf("stage %d: calls %+v err %v", failAt, rec.calls, err)
		}
		if failAt == 0 && (err != nil || len(rec.calls) != 2 || len(rec.args[1]) != 0) {
			t.Fatalf("successful transport %+v err %v", rec, err)
		}
		if strings.Contains(strings.Join(rec.calls, " "), "private") || len(rec.args[0]) != 1 ||
			rec.args[0][0] != sql {
			t.Fatalf("unexpected statement transport %+v", rec)
		}
	}
}

func TestStepBatchExposesOnlyTrustedData(t *testing.T) {
	const update = "UPDATE sage.config SET value = value"
	const dataDO = "DO $$ BEGIN DELETE FROM sage.config WHERE false; END $$"
	const mixedDO = "DO $$ BEGIN DELETE FROM sage.config; DROP TABLE sage.config; END $$"
	const setting = "SET LOCAL lock_timeout = '1s'"
	trusted := withMigrationLedger(context.Background(), loadedLedger(nil))
	for _, tc := range []struct {
		ctx    context.Context
		batch  []string
		direct bool
	}{
		{trusted, []string{update}, true},
		{trusted, []string{setting, update, dataDO}, true},
		{trusted, []string{setting, update, "DROP TABLE sage.config"}, false},
		{trusted, []string{mixedDO}, false},
		{trusted, []string{update + ";DROP TABLE sage.config"}, false},
		{context.Background(), []string{update}, false},
	} {
		rec := &stepBatchRecorder{}
		if err := execStepBatch(tc.ctx, rec, tc.batch); err != nil {
			t.Fatal(err)
		}
		sql := strings.Join(tc.batch, ";")
		if tc.direct {
			if len(rec.calls) != 1 || rec.calls[0] != sql || len(rec.args[0]) != 0 {
				t.Errorf("expected visible data batch %q, got %+v", sql, rec)
			}
		} else if len(rec.calls) != 2 || rec.calls[0] != bindStepSQL ||
			rec.calls[1] != executeStepSQL || len(rec.args[0]) != 1 || rec.args[0][0] != sql {
			t.Errorf("expected bound batch %q, got %+v", sql, rec)
		}
	}
	rec := &stepBatchRecorder{failure: errors.New("lock timeout"), failAt: 1}
	err := execStepBatch(trusted, rec, []string{update})
	if !errors.Is(err, rec.failure) || len(rec.calls) != 1 || rec.calls[0] != update {
		t.Fatalf("failed update calls %v error %v", rec.calls, err)
	}
}

func TestStepBatchRollbackAndQuoting(t *testing.T) {
	pool := freshPool(t, "migration_batch")
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	batch := []string{
		"CREATE TABLE public.example(i text)",
		"INSERT INTO public.example VALUES ('$step$')",
		"DO $$ BEGIN INSERT INTO public.example VALUES ('second'); END $$",
	}
	if err := execStepBatch(ctx, tx, batch); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM public.example").Scan(&count); err != nil || count != 2 {
		t.Fatalf("rows %d err %v", count, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var absent bool
	err = pool.QueryRow(ctx, "SELECT to_regclass('public.example') IS NULL").Scan(&absent)
	if err != nil || !absent {
		t.Fatalf("DDL leaked after rollback absent=%v err=%v", absent, err)
	}
}
