package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/sqlast"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// No concurrent access tests: the startup line is logged once per
// database from that database's own start-up path.

// Nil/empty: no pool logs nothing.
func TestLogDoctorCountsNilPool(t *testing.T) {
	var info, warn warnRecorder
	logDoctorCounts(context.Background(), nil, "app", info.warn, warn.warn)
	if len(info.lines)+len(warn.lines) != 0 {
		t.Fatalf("logged %q %q for no pool", info.lines, warn.lines)
	}
}

// Error propagation: an unreachable database logs one WARN naming the
// failed check and the command that lists the fixes.
func TestLogDoctorCountsUnreachableWarnsOnce(t *testing.T) {
	pool, err := pgxpool.New(context.Background(),
		"postgres://u:pw-not-logged@127.0.0.1:1/x?connect_timeout=2")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	var info, warn warnRecorder
	logDoctorCounts(context.Background(), pool, "app", info.warn, warn.warn)
	if len(info.lines) != 0 || len(warn.lines) != 1 {
		t.Fatalf("info %q warn %q, want exactly one warning", info.lines, warn.lines)
	}
	line := warn.lines[0]
	parser := "1 pass, 0 warn"
	if !sqlast.Available() {
		parser = "0 pass, 1 warn"
	}
	for _, want := range []string{`"app"`, parser, "1 fail", "7 unknown",
		"failed: connection", "pg_sage doctor"} {
		if !strings.Contains(line, want) {
			t.Fatalf("warning %q lacks %q", line, want)
		}
	}
	if strings.Contains(line, "pw-not-logged") {
		t.Fatalf("warning carries the password: %q", line)
	}
}

// Happy path (DB): a superuser on the test server logs the counts at
// INFO, the model, notification and meta checks left out.
func TestLogDoctorCountsDBHealthyIsInfo(t *testing.T) {
	pool := testdb.PoolFor(t, testdb.CreateDatabase(t, "doctor_startup"))
	var info, warn warnRecorder
	logDoctorCounts(context.Background(), pool, "app", info.warn, warn.warn)
	if len(warn.lines) != 0 || len(info.lines) != 1 {
		t.Fatalf("info %q warn %q, want one INFO line", info.lines, warn.lines)
	}
	if !strings.Contains(info.lines[0], "0 fail") || !strings.Contains(info.lines[0],
		"0 unknown") || !strings.Contains(info.lines[0], "provider SM") {
		t.Fatalf("info line %q, want 0 fail, 0 unknown and provider SM", info.lines[0])
	}
}

// The CI matrix supplies both sides of the PG14 boundary. An interrupted
// second run must not reuse the first run's support notice.
func TestLogDoctorCountsDBCommunitySupport(t *testing.T) {
	pool := testdb.PoolFor(t, testdb.CreateDatabase(t, "doctor_community"))
	ctx := context.Background()
	var major int
	const sql = "SELECT pg_catalog.current_setting('server_version_num')::int / 10000"
	if err := pool.QueryRow(ctx, sql).Scan(&major); err != nil || major < 14 {
		t.Fatalf("read test server major = %d, error %v", major, err)
	}
	var info, warn warnRecorder
	logDoctorCounts(ctx, pool, "orders", info.warn, warn.warn)
	if len(info.lines) != 1 || len(warn.lines) != 0 {
		t.Fatalf("want one INFO for compatible PG%d, got %q, %q", major, info.lines, warn.lines)
	}
	line := strings.ToLower(info.lines[0])
	if strings.ContainsAny(line, "\r\n") || !strings.Contains(line, "0 fail, 0 unknown") ||
		!strings.Contains(line, "provider sm") || !strings.Contains(line, "pg_sage doctor") {
		t.Fatalf("incomplete startup summary on PG%d: %q", major, line)
	}
	const end = "2026-11-12"
	if major == 14 {
		for _, want := range []string{"postgresql 14", "community support", end, "upgrade",
			"ended", "provider's support dates"} {
			if strings.Count(line, want) != 1 {
				t.Errorf("want %q once in the PG14 startup summary: %q", want, line)
			}
		}
	} else if strings.Contains(line, end) || strings.Contains(line, "postgresql 14") {
		t.Errorf("unexpected PG14 notice on PG%d: %q", major, line)
	}

	stopped, cancel := context.WithCancel(ctx)
	cancel()
	logDoctorCounts(stopped, pool, "other", info.warn, warn.warn)
	if len(info.lines) != 1 || len(warn.lines) != 1 ||
		!strings.Contains(warn.lines[0], "failed: connection") ||
		!strings.Contains(warn.lines[0], "pg_sage doctor") || strings.Contains(warn.lines[0], end) {
		t.Fatalf("want one failure with no inferred version: %q, %q", info.lines, warn.lines)
	}
}
