package cases

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/sre/probes"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Snapshot races of the case diagnostics on real PostgreSQL. A backend
// reads every session's activity (pg_stat_activity and the
// pg_stat_progress_* views) once per transaction, at its first such read,
// and keeps it until the transaction ends, while pg_ls_tmpdir() and
// clock_timestamp() are read live. An operator steps through a diagnostic
// script in one read-only transaction (runDiagnosticSteps); each statement
// must read the sessions as they are when it runs, not as the script's
// first activity read saw them. The server changes between two statements
// here, in that order, so no timing decides the outcome. The last test
// runs every script as a pg_monitor role: discarding that read needs no
// more privilege than the probes do.

const diagMonitorRole = "case_diag_monitor"

// backendStart reads conn's own backend_start.
func backendStart(t *testing.T, conn *pgx.Conn) time.Time {
	t.Helper()
	var start time.Time
	if err := conn.QueryRow(context.Background(), `SELECT backend_start
		FROM pg_catalog.pg_stat_activity WHERE pid = pg_catalog.pg_backend_pid()`).
		Scan(&start); err != nil {
		t.Fatalf("read backend_start: %v", err)
	}
	return start
}

// openSpillingCursor leaves conn idle in a transaction whose cursor holds
// a sort spilled to temp files: pg_ls_tmpdir lists them under its pid
// until the connection closes.
func openSpillingCursor(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	_, err := conn.PgConn().Exec(context.Background(), `BEGIN; SET LOCAL work_mem = '64kB';
		DECLARE spill CURSOR FOR SELECT g FROM generate_series(1, 200000) g
		ORDER BY md5(g::text); FETCH 1 FROM spill;`).ReadAll()
	if err != nil {
		t.Fatalf("open a spilling cursor: %v", err)
	}
}

// Race (runaway): long_transactions, the script's first statement, reads
// the sessions; then a new session spills a sort to temp files.
// temp_file_holders reads those files live, so their holder must carry
// that session's own activity (this database, idle in its transaction, its
// backend_start), not "gone" from another database because the
// transaction's first read never saw it.
func TestRunawayDiagnosticNamesTheLiveSessionOfALateSpill(t *testing.T) {
	dsn := guardedDSN(t)
	admin, observer := diagConnect(t, dsn, ""), diagConnect(t, dsn, "")
	var pid int64
	var started time.Time
	results := runDiagnosticSteps(t, admin, "diagnose_runaway_query", func(next probes.ID) {
		if next != probes.TempFileHolders {
			return
		}
		spiller := diagConnect(t, dsn, "")
		pid, started = diagPID(t, spiller), backendStart(t, spiller)
		openSpillingCursor(t, spiller)
		waitForCount(t, observer, 1, `SELECT LEAST(count(*), 1) FROM pg_catalog.pg_ls_tmpdir()
			WHERE (pg_catalog.regexp_match(name, '^pgsql_tmp([0-9]+)\.'))[1]::int8 = $1`, pid)
	})
	rows := rowsWith(results[probes.TempFileHolders], "pid", pid)
	if len(rows) != 1 {
		t.Fatalf("temp_file_holders rows of the spilling pid %d = %v, want one", pid, rows)
	}
	got := rows[0]
	start, _ := got["backend_start"].(time.Time)
	if got["state"] != "idle in transaction" || got["in_current_database"] != true ||
		!start.Equal(started) {
		t.Fatalf("temp file holder %d = state %v, in_current_database %v, backend_start %v;"+
			" want its live session: idle in transaction, true, %v", pid, got["state"],
			got["in_current_database"], got["backend_start"], started)
	}
}

// vacuumRaceFixture creates a disposable database (testdb.CreateDatabase)
// whose 250,000-row table has autovacuum off, so only the test's VACUUM
// runs on it, and returns the database's DSN.
func vacuumRaceFixture(t *testing.T) string {
	t.Helper()
	dsn := testdb.CreateDatabase(t, "case diag vacuum race")
	owner := diagConnect(t, dsn, "")
	diagExec(t, owner, "CREATE TABLE vacuum_race (id int) WITH (autovacuum_enabled = false)")
	diagExec(t, owner, "INSERT INTO vacuum_race SELECT g FROM generate_series(1, 250000) g")
	return dsn
}

// startThrottledVacuum starts a VACUUM of vacuum_race on its own session,
// throttled to a page per 100 ms (vacuum_cost_limit 1), so it scans for
// minutes, until cleanup cancels it. It returns that session's pid.
func startThrottledVacuum(t *testing.T, dsn string) int64 {
	t.Helper()
	conn := diagConnect(t, dsn, "")
	diagExec(t, conn, "SET vacuum_cost_delay = '100ms'")
	diagExec(t, conn, "SET vacuum_cost_limit = 1")
	pid := diagPID(t, conn)
	blockInBackground(t, conn, "VACUUM vacuum_race")
	return pid
}

// Race (vacuum pressure): xmin_horizon reads the sessions and their vacuum
// progress; then a VACUUM starts. vacuum_progress, the next statement,
// must list that VACUUM scanning its table, not the transaction's earlier
// picture in which no VACUUM ran.
func TestVacuumPressureDiagnosticListsAVacuumThatStartedAfterTheXminRead(t *testing.T) {
	dsn := vacuumRaceFixture(t)
	admin, observer := diagConnect(t, dsn, ""), diagConnect(t, dsn, "")
	var pid int64
	results := runDiagnosticSteps(t, admin, "diagnose_vacuum_pressure", func(next probes.ID) {
		if next != probes.VacuumProgress {
			return
		}
		pid = startThrottledVacuum(t, dsn)
		waitForCount(t, observer, 1, `SELECT count(*) FROM pg_catalog.pg_stat_progress_vacuum
			WHERE pid = $1`, pid)
	})
	rows := rowsWith(results[probes.VacuumProgress], "pid", pid)
	if len(rows) != 1 || rows[0]["relation"] != "public.vacuum_race" ||
		rows[0]["autovacuum"] != false {
		t.Fatalf("vacuum_progress rows of the VACUUM in pid %d = %v (all rows %v), want it"+
			" scanning public.vacuum_race", pid, rows, results[probes.VacuumProgress])
	}
}

// Managed providers grant pg_monitor, never superuser: every diagnostic
// script, its snapshot discards included, runs read-only as a LOGIN role
// that holds pg_monitor and nothing else.
func TestDiagnosticScriptsRunAsAPgMonitorRole(t *testing.T) {
	dsn := guardedDSN(t)
	admin := diagConnect(t, dsn, "")
	diagExec(t, admin, `DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = '`+diagMonitorRole+`') THEN
    CREATE ROLE `+diagMonitorRole+` LOGIN NOSUPERUSER PASSWORD 'monitor';
  END IF;
END $$`)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS "+diagMonitorRole)
	})
	diagExec(t, admin, "GRANT pg_monitor TO "+diagMonitorRole)
	monitor := guardedConnect(t, dsn, diagMonitorRole, "monitor")
	for action, ids := range diagnosticProbes {
		if got := runDiagnostic(t, monitor, action); len(got) != len(ids) {
			t.Fatalf("%s as %s: results for %d of %d probes", action, diagMonitorRole,
				len(got), len(ids))
		}
	}
}
