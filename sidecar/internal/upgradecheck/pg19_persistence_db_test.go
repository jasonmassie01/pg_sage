package upgradecheck

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The reporter concurrency case lives in pg19_review_db_test.go. Here the
// real daily results must survive the normal analyzer filter and SQL upsert.
func TestPG19ProofDailyPersistence(t *testing.T) {
	testdb.SkipUnlessLive(t)
	d := newDBOn(t, testdb.Exclusive(t, "isolate the global default on a fixture role"), "")
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	mon := NewMonitor(d.pool, MonitorOptions{Provider: func() string { return "rds" },
		Now: func() time.Time { return at("2026-12-28") },
		Due: func(int, time.Time) bool { return true }})
	if d.major >= 19 {
		got, err := mon.Detect(d.ctx)
		if err != nil || len(got) != 0 || mon.ReviewCoverage().State != analyzer.CoverageSuccess {
			t.Fatalf("monitor should avoid same-major check: %d findings, err=%v", len(got), err)
		}
		return
	}
	// PostgreSQL reserves the prefix pg_. Use it inside the role name.
	role := "fixture_pg_sage_" + randomSuffix(t)
	rid := pgx.Identifier{role}.Sanitize()
	d.exec(t, "CREATE ROLE "+rid+" NOLOGIN")
	t.Cleanup(func() { d.exec(t, "DROP ROLE "+rid) })
	d.exec(t, "ALTER ROLE "+rid+" SET escape_string_warning=on",
		"CREATE EXTENSION IF NOT EXISTS pg_stat_statements",
		`CREATE FUNCTION public.bad_override() RETURNS int LANGUAGE sql
            SET standard_conforming_strings=off AS 'SELECT 1'`)
	all, err := mon.Detect(d.ctx)
	if err != nil || mon.ReviewCoverage().State != analyzer.CoverageSuccess {
		t.Fatalf("daily check failed: %v coverage=%+v", err, mon.ReviewCoverage())
	}
	verifyDailyRows(t, d, all, role)
}

func verifyDailyRows(t *testing.T, d liveDB, all []analyzer.Finding, role string) {
	t.Helper()
	inserted, err := analyzer.UpsertFindingsWithResult(d.ctx, d.pool, all)
	if err != nil || len(inserted.Failed) != 0 || len(inserted.Opened) != len(all) {
		t.Errorf("opened=%d reported=%d failed=%d err=%v", len(inserted.Opened), len(all),
			len(inserted.Failed), err)
	}
	for id, want := range map[string]Status{"U2": Unknown, "U6": Block, "U7": Unknown} {
		var state, rows, why, severity string
		key := fmt.Sprintf("PostgreSQL %d to 19 via pg_upgrade: %s", d.major, id)
		err := d.pool.QueryRow(d.ctx, `SELECT detail->>'status', detail->>'rows',
            detail->>'reason', severity FROM sage.findings WHERE category=$1
            AND object_identifier=$2 AND status='open'`, Category, key).
			Scan(&state, &rows, &why, &severity)
		if err != nil || state != string(want) || why == "" {
			t.Errorf("%s: expected open %s finding, got %q err=%v", id, want, state, err)
		}
		if id == "U6" && (severity != "warning" || !strings.Contains(rows, role) ||
			!strings.Contains(rows, "bad_override")) {
			t.Errorf("the stored alert lost an incompatible role or routine: severity=%q", severity)
		}
	}
}
