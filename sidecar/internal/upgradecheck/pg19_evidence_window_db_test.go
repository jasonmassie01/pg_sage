package upgradecheck

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This fixture needs one persistent session. There is no concurrent DDL.
// TestPG19UpgradeMonitorScopeAndTransitions exercises concurrent readers.
func TestPG19WarningBeforeReconnect(t *testing.T) {
	d := newDB(t, "")
	if current19Source(t, d) {
		return
	}
	cfg := d.cfg.Copy()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(d.ctx, cfg)
	if err != nil {
		t.Fatalf("open one-session fixture: %v", err)
	}
	defer pool.Close()
	d.pool = pool
	alter := "ALTER DATABASE " + pgx.Identifier{d.name}.Sanitize() + " "
	previous := liveSession(t, d)
	d.exec(t, alter+"SET escape_string_warning TO on")
	checkStoredWarning(t, d, previous, "default", true)
	db19Visible(t, d, db19Warning, "on")
	current := liveSession(t, d)
	if current == previous {
		t.Fatalf("reconnect used the same session %d", previous)
	}
	checkStoredWarning(t, d, current, "database", true)
	d.exec(t, alter+"RESET escape_string_warning")
	checkStoredWarning(t, d, current, "database", false)
	d.pool.Reset()
	checkStoredWarning(t, d, liveSession(t, d), "default", false)
}

func liveSession(t *testing.T, d liveDB) int32 {
	t.Helper()
	var pid int32
	if err := d.pool.QueryRow(d.ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil || pid <= 0 {
		t.Fatalf("session PID %d, error %v", pid, err)
	}
	return pid
}

func checkStoredWarning(t *testing.T, d liveDB, pid int32, source string, blocked bool) {
	t.Helper()
	var current int32
	var setting, origin string
	var readErr error
	opts := Options{inTx: func(ctx context.Context, tx pgx.Tx) {
		const sql = `SELECT pg_backend_pid(),setting,source FROM pg_catalog.pg_settings
			WHERE name='escape_string_warning'`
		readErr = tx.QueryRow(ctx, sql).Scan(&current, &setting, &origin)
	}}
	rep, err := Run(d.ctx, d.pool, Target{Major: 19, Method: PGUpgrade}, opts)
	if err != nil || readErr != nil || pid != current || origin != source || setting != "on" {
		t.Fatalf("run=%v read=%v pid %d/%d value=%s source %s/%s", err, readErr,
			current, pid, setting, origin, source)
	}
	u := mustCheck(t, rep, "U6")
	if blocked {
		if u.Status != Block || u.Total != 1 || len(u.Rows) != 1 {
			t.Fatalf("one stored database default should block even before reconnect: %+v", u)
		}
		db19Evidence(t, u, db19Issue{db19Warning, "on", "database", d.name})
		return
	}
	if u.Total != 0 || len(u.Rows) != 0 {
		t.Fatalf("cleared default still in upgrade report with session source %s: %+v", source, u)
	}
	// A backend that inherited the cleared default cannot distinguish
	// the clean launch from one that still supplies the removed option.
	if source == "database" {
		if u.Status != Unknown || !u.Incomplete || !strings.Contains(u.Reason, db19Warning) ||
			!strings.Contains(u.Reason, "startup") || u.SQLState != "" {
			t.Fatalf("retained default obscures the startup value: %+v", u)
		}
	} else if u.Status != Pass || u.Incomplete {
		t.Fatalf("fresh default session should clear the warning: %+v", u)
	}
}

// Exercise both sides of the cap. A total and length alone cannot
// distinguish real evidence from repeated rows.
func TestPG19SettingsSampleIdentities(t *testing.T) {
	d := newDB(t, "")
	if current19Source(t, d) {
		return
	}
	objects := map[string]bool{}
	for i := 0; i <= MaxRows; i++ {
		name := fmt.Sprintf("probe_%03d", i)
		fn := pgx.Identifier{"public", name}.Sanitize()
		d.exec(t, "CREATE FUNCTION "+fn+"() RETURNS int LANGUAGE sql "+
			"SET escape_string_warning TO on AS 'SELECT 1'")
		objects["public."+name+"()"] = true
		if len(objects) < MaxRows-1 {
			continue
		}
		u := pg19Settings(t, d, Target{Major: 19, Method: PGUpgrade})
		if u.Status != Block || u.Total != len(objects) || len(u.Rows) != min(MaxRows, len(objects)) {
			t.Fatalf("expected %d routine settings before sampling, got %s total=%d shown=%d",
				len(objects), u.Status, u.Total, len(u.Rows))
		}
		seen := map[string]bool{}
		for _, row := range u.Rows {
			obj := row["object"]
			if !objects[obj] || seen[obj] {
				t.Fatalf("unexpected or repeated routine %q", obj)
			}
			seen[obj] = true
			db19Evidence(t, u, db19Issue{db19Warning, "on", "routine", obj})
		}
	}
}

// Verify the content as well as daily deduplication.
func TestPG19DailySettingEvidence(t *testing.T) {
	d := newDB(t, "")
	if current19Source(t, d) {
		return
	}
	d.exec(t, `CREATE FUNCTION public.daily_probe() RETURNS int LANGUAGE sql
		 SET escape_string_warning TO on AS 'SELECT 1'`)
	now := at("2026-12-28")
	m := NewMonitor(d.pool, MonitorOptions{
		Now: func() time.Time { return now },
		Due: func(int, time.Time) bool { return true },
	})
	id := fmt.Sprintf("PostgreSQL %d to 19 via pg_upgrade: U6", d.major)
	got, err := m.Detect(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, f := range got {
		if f.Detail["check"] != "U6" && f.ObjectIdentifier != id {
			continue
		}
		count++
		if f.ObjectIdentifier != id || f.Category != Category || f.Severity != "warning" ||
			f.Detail["check"] != "U6" || f.Detail["total"] != 1 || f.Detail["status"] != "block" ||
			f.Detail["target_major"] != 19 || f.Detail["source_major"] != d.major ||
			f.RecommendedSQL != "" || f.RollbackSQL != "" ||
			!strings.Contains(f.Recommendation, db19Warning) {
			t.Fatalf("daily upgrade evidence missing or action suggested: %+v", f)
		}
		rows, _ := f.Detail["rows"].([]any)
		if len(rows) != 1 {
			t.Fatalf("expected a single routine as evidence, got %v", rows)
		}
		row, _ := rows[0].(map[string]any)
		if row["object"] != "public.daily_probe()" || row["source"] != "routine" ||
			row["name"] != db19Warning || row["setting"] != "on" {
			t.Fatalf("expected the stored routine override, got %v", row)
		}
	}
	if count != 1 {
		t.Fatalf("got %d U6 findings, want one", count)
	}
	d.exec(t, "ALTER FUNCTION public.daily_probe() RESET escape_string_warning")
	now = now.Add(24 * time.Hour)
	if got := detectIDs(t, d, m); got[id] != "" || len(m.LastEvaluatedCategories()) != 1 {
		t.Fatalf("fixed routine did not clear its daily warning: %v", got)
	}
}

// The former setting no longer exists on 19. Require the version boundary
// even when these older-source cases are selected by the complete suite.
func current19Source(t *testing.T, d liveDB) bool {
	t.Helper()
	if d.major < 19 {
		return false
	}
	if d.major != 19 {
		t.Fatalf("unknown source PG%d for the PG19 settings fixture", d.major)
	}
	const sql = "SELECT count(*) FROM pg_catalog.pg_settings WHERE name=$1"
	var n int
	if err := d.pool.QueryRow(d.ctx, sql, db19Warning).Scan(&n); err != nil || n != 0 {
		t.Fatalf("PG19 unexpected %s rows %d: %v", db19Warning, n, err)
	}
	db19Refusal(t, d)
	m := NewMonitor(d.pool, MonitorOptions{Due: func(int, time.Time) bool { return true }})
	got, err := m.Detect(d.ctx)
	if err != nil || len(got) != 0 || len(m.LastEvaluatedCategories()) != 1 {
		t.Fatalf("same-major monitor returned %d findings, %v", len(got), err)
	}
	return true
}
