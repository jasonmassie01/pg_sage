package migration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	nineCreate = "CREATE TABLE app.docs(id int, payload json, detail jsonb)"
	nineIndex  = "CREATE INDEX CONCURRENTLY docs_ix ON app.docs"
	nineMat    = "REFRESH MATERIALIZED VIEW CONCURRENTLY app.mv"
)

// Independent readers share no state. Keep a positive case alongside every
// refusal so a blanket warning cannot satisfy the tests.
func TestReaderNineScriptIndex(t *testing.T) {
	t.Parallel()
	for major := 14; major <= 19; major++ {
		for _, keys := range []string{"(payload)", " USING btree (id,payload DESC)"} {
			st := readerSafetyLast(t, nineCreate+";"+nineIndex+keys, major)
			readerEightNoCopy(t, st)
			if !strings.Contains(strings.ToLower(st.Note), "btree") {
				t.Errorf("PG%d: missing operator class guidance: %+v", major, st)
			}
		}
		for _, keys := range []string{"(detail)", "(id) INCLUDE (payload)"} {
			st := readerSafetyLast(t, nineCreate+";"+nineIndex+keys, major)
			if st.Verdict != VerdictSafe {
				t.Errorf("PG%d lost valid JSONB or payload: %+v", major, st)
			}
		}
	}
}

func TestReaderNineRefreshModes(t *testing.T) {
	t.Parallel()
	for major := 14; major <= 19; major++ {
		for _, prefix := range []string{nineMat, "REFRESH MATERIALIZED VIEW app.mv"} {
			st := readerSafetyLast(t, prefix+" WITH /* reason */ NO DATA", major)
			readerEightNoCopy(t, st)
			if !strings.Contains(strings.ToUpper(st.Note), "NO DATA") {
				t.Errorf("PG%d missing incompatible mode explanation: %+v", major, st)
			}
			if prefix == nineMat {
				continue
			}
			if len(st.Hazards) != 1 || st.Hazards[0].LockLevel != lockAccessExclusive ||
				st.Hazards[0].SafeAlternative != "" {
				t.Errorf("lost lock or recommended impossible refresh: %+v", st)
			}
		}
		for _, q := range []string{nineMat, nineMat + " WITH DATA",
			"REFRESH MATERIALIZED VIEW CONCURRENTLY app.\"WITH NO DATA\""} {
			st := readerSafetyLast(t, q, major)
			if (st.Verdict == VerdictSafe) != parserAvailable {
				t.Errorf("PG%d valid native or conservative portable refresh: %+v", major, st)
			}
		}
	}
}

func requireNineRejected(t *testing.T, err error, code string) {
	t.Helper()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("server rejection %v, want SQLSTATE %s", err, code)
	}
	t.Logf("measured server rejection %s: %s", pe.Code, pe.Message)
}

func TestReaderNineLiveIndex(t *testing.T) {
	ctx, pool := readerEightPool(t)
	const invalid = nineIndex + "(payload)"
	const valid = nineIndex + "(detail) INCLUDE (payload)"
	r, err := Review(ctx, pool, nineCreate+";"+invalid, ReviewOptions{})
	if err != nil || len(r.Statements) != 2 || r.Statements[0].Verdict != VerdictSafe {
		t.Fatalf("table declaration: %+v %v", r, err)
	}
	readerEightNoCopy(t, r.Statements[1])
	mustExecAll(t, ctx, pool, nineCreate, "ALTER TABLE app.docs ADD x xml, ADD v varchar(12)")
	for _, sql := range []string{invalid, nineIndex + "(id,x)",
		"CREATE INDEX docs_ix ON app.docs(payload)"} {
		r, err := Review(ctx, pool, sql, ReviewOptions{})
		if err != nil || len(r.Statements) != 1 {
			t.Fatalf("catalog: %+v %v", r, err)
		}
		readerEightNoCopy(t, r.Statements[0])
		_, err = pool.Exec(ctx, sql)
		requireNineRejected(t, err, "42704")
	}
	for _, sql := range []string{valid, "CREATE INDEX CONCURRENTLY v_ix ON app.docs(v)"} {
		r, err := Review(ctx, pool, sql, ReviewOptions{})
		if err != nil || r.ExitCode() != 0 || len(r.Statements) != 1 {
			t.Fatalf("lost live B-tree control: %+v %v", r, err)
		}
		mustExecAll(t, ctx, pool, sql)
	}
}

func TestReaderNineLiveRefresh(t *testing.T) {
	ctx, pool := readerEightPool(t)
	mustExecAll(t, ctx, pool, "CREATE MATERIALIZED VIEW app.mv AS SELECT 1 AS id")
	reject := func(sql, code string) {
		t.Helper()
		r, err := Review(ctx, pool, sql, ReviewOptions{})
		if err != nil || len(r.Statements) != 1 {
			t.Fatalf("refresh: %+v %v", r, err)
		}
		readerEightNoCopy(t, r.Statements[0])
		_, err = pool.Exec(ctx, sql)
		requireNineRejected(t, err, code)
	}
	reject(nineMat, "55000")
	mustExecAll(t, ctx, pool, "CREATE UNIQUE INDEX mv_partial ON app.mv(id) WHERE id>0")
	reject(nineMat, "55000")
	mustExecAll(t, ctx, pool, "CREATE UNIQUE INDEX mv_key ON app.mv(id)")
	reject(nineMat+" WITH NO DATA", "42601")
	mustExecAll(t, ctx, pool, "REFRESH MATERIALIZED VIEW app.mv WITH NO DATA")
	reject(nineMat, "0A000")
	mustExecAll(t, ctx, pool, "REFRESH MATERIALIZED VIEW app.mv WITH DATA")
	r, err := Review(ctx, pool, nineMat, ReviewOptions{})
	if err != nil || len(r.Statements) != 1 || (r.ExitCode() == 0) != parserAvailable {
		t.Fatalf("populated and indexed: %+v %v", r, err)
	}
	mustExecAll(t, ctx, pool, nineMat)
	if parserAvailable {
		stop, cancel := context.WithCancel(ctx)
		cancel()
		r, err = Review(stop, pool, nineMat, ReviewOptions{PGVersion: 19})
		if !errors.Is(err, ErrCatalogUnavailable) || r.ExitCode() == 0 {
			t.Fatalf("unreadable refresh catalog: %+v %v", r, err)
		}
	}
}
