package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The source of an upgrade must be older than the requested target. Exercise
// the refusal on PG19 and the hidden configuration on PG14 through PG18.
func TestPG19UpgradeStoredSettings(t *testing.T) {
	d := newDB(t, "")
	target := Target{Major: 19, Provider: "self-managed"}
	if d.major >= 19 {
		_, err := Run(d.ctx, d.pool, target, Options{})
		if !errors.Is(err, ErrInvalidTarget) || !strings.Contains(err.Error(), "must be above") {
			t.Fatalf("expected same-major refusal, got %v", err)
		}
		return
	}
	role := "pgsage_19_" + randomSuffix(t)
	rid := pgx.Identifier{role}.Sanitize()
	db := pgx.Identifier{d.name}.Sanitize()
	// Utility statements require identifiers instead of value parameters.
	d.exec(t, "CREATE ROLE "+rid+" NOLOGIN")
	t.Cleanup(func() {
		if _, err := d.pool.Exec(d.ctx, "DROP ROLE "+rid); err != nil {
			t.Errorf("remove fixture role: %v", err)
		}
	})
	d.exec(t, "ALTER ROLE "+rid+" SET standard_conforming_strings = off",
		"ALTER ROLE "+rid+" IN DATABASE "+db+" SET escape_string_warning = on",
		"ALTER DATABASE "+db+" SET escape_string_warning = off",
		"ALTER DATABASE "+db+" SET standard_conforming_strings = off",
		`CREATE FUNCTION public.bad_strings() RETURNS int LANGUAGE sql
            SET standard_conforming_strings = false AS 'SELECT 1'`,
		`CREATE FUNCTION public.bad_escape() RETURNS int LANGUAGE sql
            SET escape_string_warning = on AS 'SELECT 2'`,
		`CREATE FUNCTION public.good_strings() RETURNS int LANGUAGE sql
            SET standard_conforming_strings = on SET application_name = 'not_for_u6'
            AS 'SELECT 3'`)
	checkPG19Evidence(t, d, target, role)
	d.exec(t, "ALTER ROLE "+rid+" RESET ALL", "ALTER ROLE "+rid+" IN DATABASE "+db+" RESET ALL",
		"ALTER DATABASE "+db+" RESET ALL",
		"DROP FUNCTION public.bad_strings(), public.bad_escape()")
	d.pool.Reset()
	got := pg19Settings(t, d, target)
	if got.Status != Pass || got.Total != 0 || len(got.Rows) != 0 {
		t.Errorf("corrected fixture should be clear, got %+v", got)
	}
}

func pg19Settings(t *testing.T, d liveDB, target Target) Check {
	t.Helper()
	rep, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil {
		t.Fatalf("PG%d to %d: %v", d.major, target.Major, err)
	}
	return mustCheck(t, rep, "U6")
}

func checkPG19Evidence(t *testing.T, d liveDB, target Target, role string) {
	t.Helper()
	got := pg19Settings(t, d, target)
	if got.Status != Block || got.Total != 6 || len(got.Rows) != 6 {
		t.Fatalf("PG%d needs six distinct stored blockers, got %+v", d.major, got)
	}
	for _, name := range []string{"standard_conforming_strings", "escape_string_warning"} {
		hits := 0
		for _, r := range got.Rows {
			if r["name"] == name && r["change"] != "" {
				hits++
			}
		}
		if hits != 3 {
			t.Errorf("%s should appear in three settings, got %+v", name, got.Rows)
		}
	}
	text := fmt.Sprint(got.Rows)
	for _, subject := range []string{role, d.name, "bad_strings", "bad_escape"} {
		if !strings.Contains(text, subject) {
			t.Errorf("missing %q in %s", subject, text)
		}
	}
	for _, hidden := range []string{"good_strings", "not_for_u6", "SELECT 1"} {
		if strings.Contains(text, hidden) {
			t.Errorf("U6 included unrelated evidence %q", hidden)
		}
	}
	brief, err := BuildBrief(d.ctx, d.pool, Target{Provider: target.Provider}, BriefOptions{})
	if err != nil || brief.Target.Major != 19 {
		t.Fatalf("target=%d error=%v", brief.Target.Major, err)
	}
	for _, b := range brief.Blockers.Items {
		if b.Check == "U6" && b.Total == 6 && strings.Contains(b.Reason, "escape_string_warning") &&
			strings.Contains(b.Reason, "standard_conforming_strings") {
			return
		}
	}
	t.Fatalf("the default brief omitted the incompatible settings: %+v", brief.Blockers)
}

func TestPG19UpgradeMonitorScopeAndTransitions(t *testing.T) {
	d := newDB(t, "")
	now := at("2026-12-28")
	var checks atomic.Int32
	m := NewMonitor(d.pool, MonitorOptions{
		Now: func() time.Time { return now },
		Due: func(int, time.Time) bool { return true },
		Provider: func() string {
			checks.Add(1)
			return "self-managed"
		},
	})
	if m.opts.TargetMajor != 19 {
		t.Fatalf("daily monitor targets PG%d, want PG19", m.opts.TargetMajor)
	}
	if d.major >= 19 {
		if len(detectIDs(t, d, m)) != 0 || checks.Load() != 0 {
			t.Fatal("a PG19 source started an upgrade against itself")
		}
		return
	}
	other := newDB(t, "")
	d.exec(t, `CREATE FUNCTION public.bad_strings() RETURNS int LANGUAGE sql
        SET standard_conforming_strings = 0 AS 'SELECT 1'`)
	other.exec(t, "ALTER DATABASE "+pgx.Identifier{other.name}.Sanitize()+
		" SET escape_string_warning = on")
	id := fmt.Sprintf("PostgreSQL %d to 19 via pg_upgrade: U6", d.major)
	checkPG19ConcurrentMonitor(t, d, m, id)
	if checks.Load() != 1 {
		t.Fatalf("ran %d checks on the same day, want 1", checks.Load())
	}
	d.exec(t, "DROP FUNCTION public.bad_strings()")
	now = now.Add(24 * time.Hour)
	if got := detectIDs(t, d, m); got[id] != "" || checks.Load() != 2 {
		t.Errorf("fixed setting stayed open or another database leaked into the result: %v", got)
	}
	if cats := m.LastEvaluatedCategories(); len(cats) != 1 || cats[0] != Category {
		t.Errorf("monitor did not record the completed recheck: %v", cats)
	}
}

func checkPG19ConcurrentMonitor(t *testing.T, d liveDB, m *Monitor, id string) {
	t.Helper()
	var hits atomic.Int32
	var group sync.WaitGroup
	for range 3 {
		group.Add(1)
		go func() {
			defer group.Done()
			findings, err := m.Detect(d.ctx)
			if err != nil {
				t.Errorf("monitor: %v", err)
			}
			for _, f := range findings {
				if f.ObjectIdentifier == id && f.Category == Category && f.Severity == "warning" {
					hits.Add(1)
				}
			}
		}()
	}
	group.Wait()
	if hits.Load() != 1 {
		t.Errorf("wanted exactly one daily blocker notification for %s, got %d", id, hits.Load())
	}
}

func TestPG19UpgradeSettingsLimitAndCancellation(t *testing.T) {
	d := newDB(t, "")
	target := Target{Major: 19}
	if d.major >= 19 {
		_, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
		if !errors.Is(err, ErrInvalidTarget) || !strings.Contains(err.Error(), "must be above") {
			t.Fatalf("PG19 to 19 returned %v", err)
		}
		return
	}
	for i := 0; i <= MaxRows; i++ {
		name := pgx.Identifier{"public", fmt.Sprintf("escape_%02d", i)}.Sanitize()
		d.exec(t, "CREATE FUNCTION "+name+"() RETURNS int LANGUAGE sql "+
			"SET escape_string_warning = true AS 'SELECT 1'")
	}
	got := pg19Settings(t, d, target)
	if got.Status != Block || got.Total != MaxRows+1 || len(got.Rows) != MaxRows {
		t.Fatalf("settings cap discarded evidence or missed the blocker: %+v", got)
	}
	if d.major < 18 {
		prior := pg19Settings(t, d, Target{Major: 18})
		if prior.Status != Pass || prior.Total != 0 {
			t.Errorf("PG18 accepts escape_string_warning, got %+v", prior)
		}
	}
	ctx, cancel := context.WithCancel(d.ctx)
	cancel()
	rep, err := Run(ctx, d.pool, target, Options{})
	if !errors.Is(err, context.Canceled) || len(rep.Checks) > 0 {
		t.Errorf("cancelled run returned %d checks, error %v", len(rep.Checks), err)
	}
}
