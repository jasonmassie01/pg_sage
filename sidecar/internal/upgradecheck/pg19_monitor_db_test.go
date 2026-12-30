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

func pg19Settings(t *testing.T, d liveDB, target Target) Check {
	t.Helper()
	rep, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil {
		t.Fatalf("PG%d to %d: %v", d.major, target.Major, err)
	}
	return mustCheck(t, rep, "U6")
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
