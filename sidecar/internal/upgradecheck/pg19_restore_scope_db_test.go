package upgradecheck

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Use one session for the lifetime of this pool. The temporary routine
// and the reader's session defaults must not jump between connections.
func pg19Session(t *testing.T, d liveDB) liveDB {
	t.Helper()
	cfg := d.cfg.Copy()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(d.ctx, cfg)
	if err != nil {
		t.Fatalf("open one-session pool: %v", err)
	}
	t.Cleanup(pool.Close)
	d.pool = pool
	return d
}

func TestPG19TemporaryRoutineScope(t *testing.T) {
	d := newDB(t, "")
	if d.major == 19 {
		db19Refusal(t, d)
		return
	}
	worker := pg19Session(t, d)
	reader := pg19Session(t, d)
	worker.exec(t, "CREATE TEMP TABLE session_state(i int)",
		"CREATE FUNCTION pg_temp.session_fn() RETURNS int LANGUAGE sql "+
			"SET escape_string_warning TO on AS 'SELECT 1'")
	pid := liveSession(t, worker)
	if liveSession(t, reader) == pid {
		t.Fatal("expected separate reader and worker sessions")
	}
	checkTransientCatalog(t, worker, 1, 0)
	checkTransientCatalog(t, reader, 0, 1)
	checkRestoreList(t, reader, 0)
	checkRestoreList(t, worker, 0)
	d.exec(t, "CREATE FUNCTION public.session_fn() RETURNS int LANGUAGE sql "+
		"SET escape_string_warning TO on AS 'SELECT 2'")
	checkRestoreList(t, reader, 1)
	checkRestoreList(t, worker, 1)
	if liveSession(t, worker) != pid {
		t.Fatal("temporary object owner was replaced")
	}
	worker.pool.Close()
	awaitSessionEnd(t, reader, pid)
	checkTransientCatalog(t, reader, 0, 0)
	checkRestoreList(t, reader, 1)
	d.exec(t, "ALTER FUNCTION public.session_fn() RESET escape_string_warning")
	checkRestoreList(t, reader, 0)
}

func awaitSessionEnd(t *testing.T, d liveDB, pid int32) {
	t.Helper()
	const query = "SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE pid = $1"
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := d.pool.QueryRow(d.ctx, query, pid).Scan(&n); err != nil {
			t.Fatalf("read pending session: %v", err)
		}
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("session %d did not end after close", pid)
}

func checkTransientCatalog(t *testing.T, d liveDB, own, other int) {
	t.Helper()
	const q = `SELECT
		count(*) FILTER (WHERE pronamespace = pg_catalog.pg_my_temp_schema()),
		count(*) FILTER (WHERE pg_catalog.pg_is_other_temp_schema(pronamespace))
		FROM pg_catalog.pg_proc WHERE proname = 'session_fn' AND proconfig IS NOT NULL`
	var a, b int
	if err := d.pool.QueryRow(d.ctx, q).Scan(&a, &b); err != nil || a != own || b != other {
		t.Fatalf("temporary routines %d own %d other, want %d and %d: %v", a, b, own, other, err)
	}
}

func checkRestoreList(t *testing.T, d liveDB, want int) {
	t.Helper()
	u := pg19Settings(t, d, Target{Major: 19})
	if u.Total != want || len(u.Rows) != want || u.Incomplete {
		t.Errorf("want %d persistent restore risks, got %+v", want, u)
		return
	}
	if want == 0 {
		if u.Status != Pass {
			t.Errorf("no persistent issue, got %s", u.Status)
		}
		return
	}
	if u.Status != Block {
		t.Errorf("persistent default must block, got %s", u.Status)
	}
	db19Evidence(t, u, db19Issue{db19Warning, "on", "routine", "public.session_fn()"})
}

// A warning or a blocker can coexist with an evidence gap. Preserve
// both through report construction and clear them independently.
func TestPG19MixedSettingEvidence(t *testing.T) {
	d := newDB(t, "")
	if d.major == 19 {
		db19Refusal(t, d)
		return
	}
	d = pg19Session(t, d)
	d.exec(t, "SET standard_conforming_strings TO on", "SET escape_string_warning TO on")
	pid := liveSession(t, d)
	const read = `SELECT count(*) FROM pg_catalog.pg_settings
		WHERE source = 'session' AND setting = 'on'
		AND name IN ('standard_conforming_strings', 'escape_string_warning')`
	var n int
	if err := d.pool.QueryRow(d.ctx, read).Scan(&n); err != nil || n != 2 {
		t.Fatalf("expected two session defaults, got %d: %v", n, err)
	}
	checkMixedEvidence(t, d, Warn, true, 1, 0)
	d.exec(t, "CREATE FUNCTION public.extra() RETURNS int LANGUAGE sql "+
		"SET escape_string_warning TO off AS 'SELECT 3'")
	checkMixedEvidence(t, d, Block, true, 2, 1)
	d.exec(t, "RESET standard_conforming_strings")
	checkMixedEvidence(t, d, Block, false, 2, 1)
	d.exec(t, "RESET escape_string_warning")
	checkMixedEvidence(t, d, Block, false, 1, 1)
	d.exec(t, "ALTER FUNCTION public.extra() RESET escape_string_warning")
	checkMixedEvidence(t, d, Pass, false, 0, 0)
	if liveSession(t, d) != pid {
		t.Fatal("the reader changed mid-trial")
	}
}

// A session SET is evidence in the report but cannot be restored by pg_upgrade.
func checkMixedEvidence(t *testing.T, d liveDB, status Status, partial bool, total, stored int) {
	t.Helper()
	target := Target{Major: 19, Method: PGUpgrade}
	r, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := mustCheck(t, r, "U6")
	if c.Status != status || c.Total != total || c.Incomplete != partial || len(c.Rows) != total {
		t.Fatalf("want %s partial=%t total=%d, got %+v", status, partial, total, c)
	}
	if partial && !strings.Contains(c.Reason, db19Mode) {
		t.Errorf("reason lacks name of the setting requiring review: %q", c.Reason)
	}
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b.Settings == nil || b.Settings.Total != total || len(b.Settings.Rows) != total {
		t.Fatalf("brief dropped observations: want %d, got %+v", total, b.Settings)
	}
	actions := 0
	for _, item := range b.Blockers.Items {
		if item.Check != "U6" {
			continue
		}
		actions++
		if item.Total != stored || item.Reason != c.Reason {
			t.Errorf("want %d stored settings among %d findings, got %+v", stored, total, item)
		}
	}
	if actions > 1 || (actions == 1) != (status == Block) ||
		slices.Contains(b.Blockers.Unknown, "U6") != partial {
		t.Errorf("%s partial=%t, brief lost evidence: %+v", status, partial, b.Blockers)
	}
	if partial && (b.Blockers.Summary == NoBlockersFound || b.Blockers.State != SectionUnknown) {
		t.Errorf("summary must qualify incomplete evidence: %+v", b.Blockers)
	}
	checkU6Finding(t, r, c)
}

func checkU6Finding(t *testing.T, r Report, c Check) {
	t.Helper()
	count := 0
	for _, f := range Findings(r) {
		if f.Detail["check"] != "U6" {
			continue
		}
		count++
		partial, _ := f.Detail["incomplete"].(bool)
		if partial != c.Incomplete || f.Detail["status"] != string(c.Status) ||
			f.Detail["total"] != c.Total || f.Recommendation != c.Reason {
			t.Errorf("finding lost %s, partial=%t, total=%d: %+v",
				c.Status, c.Incomplete, c.Total, f.Detail)
		}
	}
	if (c.Status == Pass && count != 0) || (c.Status != Pass && count != 1) {
		t.Errorf("status %s produced %d U6 findings", c.Status, count)
	}
}
