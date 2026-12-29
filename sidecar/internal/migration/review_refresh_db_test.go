package migration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func dailyViewFixture(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx, pool := readerEightPool(t)
	mustExecAll(t, ctx, pool,
		"CREATE MATERIALIZED VIEW app.daily_sales AS SELECT 1 AS id",
		"CREATE UNIQUE INDEX daily_key ON app.daily_sales(id)")
	return ctx, pool
}

// Use a populated permanent view so the only failure is transaction mode.
func TestReviewRefreshLiveReadOnly(t *testing.T) {
	ctx, pool := dailyViewFixture(t)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer readerEightRollback(t, ctx, tx)
	_, err = tx.Exec(ctx, reviewDaily)
	requireNineRejected(t, err, "25006")
	sql := "BEGIN READ ONLY;" + reviewDaily + ";COMMIT"
	rep, err := Review(ctx, pool, sql, ReviewOptions{})
	if err != nil || rep.Static || len(rep.Statements) != 3 {
		t.Fatalf("connected review: %+v %v", rep, err)
	}
	st := rep.Statements[1]
	requireRefreshNotice(t, st, "app.daily_sales")
	if rep.ExitCode() != 1 || st.Verdict != VerdictReview || !strings.Contains(st.Note, "read-write") {
		t.Errorf("server rejected the refresh, exit=%d %+v", rep.ExitCode(), st)
	}
	rep, err = Review(ctx, pool, reviewDaily, ReviewOptions{})
	if err != nil || (rep.ExitCode() == 0) != parserAvailable {
		t.Errorf("writable control: %+v %v", rep, err)
	}
	mustExecAll(t, ctx, pool, reviewDaily)
}

func TestReviewRefreshLiveNames(t *testing.T) {
	ctx, pool := dailyViewFixture(t)
	var db string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&db); err != nil || db == "" {
		t.Fatalf("database name: %v", err)
	}
	const prefix = "REFRESH MATERIALIZED VIEW CONCURRENTLY "
	const escaped = prefix + `app.U&"daily\005Fsales"`
	mustExecAll(t, ctx, pool, escaped)
	qualified := prefix + pgx.Identifier{db}.Sanitize() + ".app.daily_sales"
	rep, err := Review(ctx, pool, qualified, ReviewOptions{})
	if err != nil || len(rep.Statements) != 1 || (rep.ExitCode() == 0) != parserAvailable {
		t.Fatalf("current database: %+v %v", rep, err)
	}
	requireRefreshNotice(t, rep.Statements[0], db+".app.daily_sales")
	rep, err = Review(ctx, pool, prefix+"otherdb.app.daily_sales", ReviewOptions{})
	if err != nil || len(rep.Statements) != 1 || rep.ExitCode() != 1 ||
		!strings.Contains(strings.ToLower(rep.Statements[0].Note), "database") {
		t.Errorf("do not use same-named local view for a different database: %+v %v", rep, err)
	}
	// A portable build has no parsed name, so it cannot consult the catalog.
	if parserAvailable {
		stop, cancel := context.WithCancel(ctx)
		cancel()
		rep, err = Review(stop, pool, escaped, ReviewOptions{PGVersion: 19})
		if !errors.Is(err, ErrCatalogUnavailable) || rep.ExitCode() == 0 ||
			!strings.Contains(err.Error(), "cancel") {
			t.Errorf("cancelled view lookup: %+v %v", rep, err)
		}
	}
}

func TestReviewRefreshLiveLocks(t *testing.T) {
	ctx, pool := readerEightPool(t)
	mustExecAll(t, ctx, pool, "CREATE TABLE app.lines (id int)",
		"INSERT INTO app.lines VALUES (1), (2)", "ANALYZE app.lines")
	const sql = "LOCK TABLE app.orders, app.lines IN ACCESS EXCLUSIVE MODE"
	readerEightHold(t, ctx, pool, readerEightLock{sql, "app.lines", "AccessExclusiveLock",
		"SELECT * FROM app.lines", lockAccessExclusive})
	rep, err := Review(ctx, pool, "BEGIN;"+sql+";COMMIT", ReviewOptions{})
	if err != nil || len(rep.Statements) != 3 || rep.ExitCode() == 0 {
		t.Fatalf("review explicit lock list: %+v %v", rep, err)
	}
	st := rep.Statements[1]
	if len(st.Hazards) != 2 || st.Hazards[0].Table != "app.orders" ||
		st.Hazards[1].Table != "app.lines" || st.Hazards[1].LockLevel != lockAccessExclusive ||
		!st.Hazards[1].SizeKnown || st.Hazards[1].LiveRows != 2 || !st.LockTimeoutMissing {
		t.Errorf("server blocked a read on the second table: %+v", st)
	}
	var count int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM app.lines").Scan(&count)
	if err != nil || count != 2 {
		t.Errorf("second target after rollback: %d %v", count, err)
	}
}
