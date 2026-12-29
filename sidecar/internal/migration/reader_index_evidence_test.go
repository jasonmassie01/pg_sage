package migration

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A name can be absent in the current catalog yet unavailable by the time
// the script executes this statement. Keep the two reader modes in agreement.
func TestReaderIndexEvidenceNames(t *testing.T) {
	t.Parallel()
	const create = "CREATE TABLE app.orders(id int, region int);"
	const first = "CREATE INDEX CONCURRENTLY ix ON app.orders(id);"
	for _, major := range []int{14, 15, 16, 17, 18, 19} {
		for _, prefix := range []string{"CREATE INDEX ", "CREATE INDEX CONCURRENTLY "} {
			for _, batch := range []string{
				create + first + prefix + "ix ON app.orders(region)",
				create + prefix + "orders ON app.orders(region)",
				"CREATE VIEW app.ix AS SELECT 1;" + prefix + "ix ON app.orders(id)",
				"CREATE SEQUENCE app.ix;" + prefix + "ix ON app.orders(id)",
				create + prefix + "ix ON app.orders(id) INCLUDE (ID)",
			} {
				st := readerSafetyLast(t, batch, major)
				readerEightNoCopy(t, st)
				if st.Note == "" {
					t.Errorf("PG%d needs a reason for %q: %+v", major, batch, st)
				}
				if prefix == "CREATE INDEX " && (len(st.Hazards) != 1 ||
					st.Hazards[0].LockLevel != "SHARE" || st.Hazards[0].Table != "app.orders") {
					t.Errorf("PG%d lost blocking lock on %q: %+v", major, batch, st)
				}
			}
		}
		for _, prefix := range []string{"", "BEGIN;CREATE TABLE app.ix(a int);ROLLBACK;",
			"CREATE TABLE archive.ix(a int);", `CREATE TABLE app."IX"(a int);`} {
			sql := create + prefix + "CREATE INDEX CONCURRENTLY ix ON app.orders(id) INCLUDE (region)"
			if st := readerSafetyLast(t, sql, major); st.Verdict != VerdictSafe {
				t.Errorf("PG%d lost independent name: %+v", major, st)
			}
		}
	}
}

func TestReaderIndexEvidenceDistinct(t *testing.T) {
	t.Parallel()
	const base = "CREATE UNIQUE INDEX ix ON app.orders(id) NULLS "
	for _, suffix := range []string{"DISTINCT", "NOT DISTINCT"} {
		sql := base + suffix
		st := readerSafetyLast(t, sql, 14)
		readerEightNoCopy(t, st)
		if st.Status != StatementUnrecognized || len(st.Hazards) != 1 ||
			st.Hazards[0].LockLevel != "SHARE" {
			t.Errorf("PG14 requires a lock warning without accepting %q: %+v", sql, st)
		}
		if parserAvailable {
			st = readerSafetyLast(t, sql, 15)
			if !strings.Contains(st.GuardedRewrite, "CONCURRENTLY ix ON app.orders(id) NULLS "+suffix) {
				t.Errorf("lost PG15 spelling: %+v", st)
			}
		}
	}
}

// Use a real catalog for the rejection and the success controls. Separate
// databases avoid cross-test DDL interference and preserve the exact names.
func TestReaderIndexEvidenceLive(t *testing.T) {
	ctx, pool := readerEightPool(t)
	const create = "CREATE INDEX CONCURRENTLY ix ON app.orders(id)"
	const second = "CREATE INDEX CONCURRENTLY ix ON app.orders(region)"
	const overlap = "CREATE INDEX CONCURRENTLY bad ON app.orders(id) INCLUDE (id)"
	for _, sql := range []string{overlap, create + ";" + second} {
		r, err := Review(ctx, pool, sql, ReviewOptions{})
		if err != nil || len(r.Statements) == 0 {
			t.Fatalf("read %q: %+v %v", sql, r, err)
		}
		readerEightNoCopy(t, r.Statements[len(r.Statements)-1])
		if r.ExitCode() == 0 {
			t.Errorf("server will reject %q but review cleared it", sql)
		}
	}
	var pe *pgconn.PgError
	_, err := pool.Exec(ctx, overlap)
	if !errors.As(err, &pe) || !strings.Contains(pe.Message, "must not intersect") {
		t.Fatalf("expected key and payload conflict, got %v", err)
	}
	mustExecAll(t, ctx, pool, create)
	if _, err := pool.Exec(ctx, second); !errors.As(err, &pe) || pe.Code != "42P07" {
		t.Fatalf("expected duplicate name, got %v", err)
	}
	const valid = "CREATE INDEX CONCURRENTLY other ON app.orders(id) INCLUDE (region)"
	r, err := Review(ctx, pool, valid, ReviewOptions{})
	if err != nil || len(r.Statements) != 1 || r.ExitCode() != 0 {
		t.Fatalf("lost valid build: %+v %v", r, err)
	}
	mustExecAll(t, ctx, pool, valid)
}
