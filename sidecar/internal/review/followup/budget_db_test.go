package followup

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
)

func TestHistoryPermissionAndClockStayLocal(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in, series{math.MinInt64, 2, 4, 5, 3})
	ctx := t.Context()
	conn, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	st := histstore.NewMonitored(conn.Conn())
	if _, err = conn.Exec(ctx, `SET TIME ZONE 'Australia/Adelaide';
        SET search_path TO public; SET default_transaction_read_only=on`); err != nil {
		t.Fatal(err)
	}
	r := Read(ctx, st, in)
	if r.Problem != "" || r.Observation == nil || r.Observation.Target == nil ||
		r.Observation.Target.AfterMS != 3 || r.Observation.From.Location() != time.UTC {
		t.Fatalf("non-UTC read-only session %+v", r)
	}
	var zone, path string
	err = conn.QueryRow(ctx, `SELECT current_setting('TimeZone'),
        current_setting('search_path')`).Scan(&zone, &path)
	if err != nil || zone != "Australia/Adelaide" || path != "public" {
		t.Fatalf("changed user settings %q %q %v", zone, path, err)
	}
	if _, err = conn.Exec(ctx, `SET ROLE pg_read_all_settings`); err != nil {
		t.Fatal(err)
	}
	r = Read(ctx, st, in)
	if _, err = conn.Exec(ctx, `RESET ROLE;RESET ALL`); err != nil {
		t.Fatal(err)
	}
	problem(t, 1, r)
	if !strings.Contains(strings.ToLower(r.Problem), "permission") {
		t.Fatalf("permission failure hidden %+v", r)
	}
}

func TestContendedOrMissingHistory(t *testing.T) {
	p := db(t)
	ctx := t.Context()
	st := histstore.NewMonitored(p)
	locked, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(ctx)
	if _, err = locked.Exec(ctx, `LOCK TABLE sage.query_store IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	r := Read(ctx, st, request())
	elapsed := time.Since(started)
	problem(t, 1, r)
	if elapsed > 1500*time.Millisecond || !strings.Contains(strings.ToLower(r.Problem), "time") {
		t.Fatalf("unbounded read %v %+v", elapsed, r)
	}
	if err := locked.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Exec(ctx, `ALTER TABLE sage.query_store RENAME TO hidden`); err != nil {
		t.Fatal(err)
	}
	r = Read(ctx, st, request())
	problem(t, 2, r)
	if !strings.Contains(strings.ToLower(r.Problem), "schema") {
		t.Fatalf("missing schema hidden %+v", r)
	}
	p.Close()
	r = Read(ctx, st, request())
	problem(t, 3, r)
	if !strings.Contains(strings.ToLower(r.Problem), "history") {
		t.Fatalf("closed pool hidden %+v", r)
	}
}

func TestNeverReportTruncatedWorkload(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in, series{math.MinInt64, 2, 4, 5, 3})
	add := func(rows int, same bool) {
		t.Helper()
		change(t, p, `INSERT INTO sage.query_store (captured_at,queryid,calls,total_exec_time,
            mean_exec_time,stats_epoch)
            SELECT $1::timestamptz,CASE WHEN $3::boolean THEN 1 ELSE i END,i,i,1,$1::timestamptz
            FROM generate_series(1,$2::int) AS i`, *in.ExecutedAt, rows, same)
		r := Read(t.Context(), histstore.NewMonitored(p), in)
		problem(t, rows, r)
		if !strings.Contains(strings.ToLower(r.Problem), "limit") {
			t.Fatalf("silent truncation %d %+v", rows, r)
		}
	}
	add(3073, false)
	change(t, p, `DELETE FROM sage.query_store WHERE queryid>0`)
	add(50001, true)
}
