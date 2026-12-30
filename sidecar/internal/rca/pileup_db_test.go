package rca

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

func noticeQueue(seconds, waiting int) analyzer.LockChain {
	return analyzer.LockChain{
		RootBlockerPID: 4281, RootBlockerQuery: "SELECT sample_marker",
		LockedRelation: "public.accounts", LockedRelations: []string{"public.accounts"},
		TotalRelations: 1, TotalBlocked: waiting, ChainDepth: 1,
		OldestWaitSince: time.Now().Add(-time.Duration(seconds) * time.Second),
	}
}

func TestLockNoticeDB_OnlyFreshPileups(t *testing.T) {
	pool, ctx := lifecycleDB(t)
	eng, db := lifecycleEngine(t, pool)
	rec, obs := &recordingDispatcher{}, analyzer.NewLockChainObserver(15*time.Second)
	eng.WithDispatcher(rec)
	fault := errors.New("probe interrupted")
	for _, tc := range []struct {
		name         string
		age, waiting int
		err          error
	}{
		{"failed", 40, 3, fault}, {"stale", 40, 3, nil}, {"short", 29, 3, nil},
		{"advisory", 40, 4, nil}, {"isolated", 45, 1, nil}, {"two", 55, 2, nil},
		{"empty", 55, 0, nil}, {"multiple tables", 40, 3, nil},
	} {
		probe := func(context.Context) ([]analyzer.Finding, error) {
			q := noticeQueue(tc.age, tc.waiting)
			q.OnlyAdvisory = tc.name == "advisory"
			if tc.name == "multiple tables" {
				q.LockedRelations = append(q.LockedRelations, "public.sales")
				q.TotalRelations = 2
			}
			if tc.name != "stale" {
				obs.Record([]analyzer.LockChain{q})
			}
			return nil, tc.err
		}
		obs.Record([]analyzer.LockChain{noticeQueue(42, 3)})
		tick := NewLockChainTicker(eng, pool, probe, 15*time.Second, noopTestLog)
		tick.WatchWaits(obs)
		if err := tick.Tick(ctx); !errors.Is(err, tc.err) {
			t.Fatalf("%s: tick = %v, want %v", tc.name, err, tc.err)
		}
		if len(rec.events) != 0 || len(openLockRows(t, ctx, pool, db)) != 0 {
			t.Fatalf("%s: unconfirmed queue created a notice", tc.name)
		}
	}
}

func TestLockNoticeDB_OnePageThroughFullFinding(t *testing.T) {
	pool, ctx := lifecycleDB(t)
	eng, db := lifecycleEngine(t, pool)
	rec, obs := &recordingDispatcher{}, analyzer.NewLockChainObserver(15*time.Second)
	eng.WithDispatcher(rec)
	age := 30
	probe := func(context.Context) ([]analyzer.Finding, error) {
		q := noticeQueue(age, 3)
		obs.Record([]analyzer.LockChain{q})
		if age < 60 {
			return nil, nil
		}
		f := chainFinding(q.RootBlockerPID, 3, 1, "active")
		f.Severity, f.Detail["oldest_wait_since"] = "critical", q.OldestWaitSince
		return []analyzer.Finding{f}, nil
	}
	tick := NewLockChainTicker(eng, pool, probe, 15*time.Second, noopTestLog)
	tick.WatchWaits(obs)
	for _, age = range []int{30, 45, 59, 60} {
		if err := tick.Tick(ctx); err != nil {
			t.Fatalf("%ds: %v", age, err)
		}
		rows, pages := openLockRows(t, ctx, pool, db), rec.byType("incident_detected")
		if len(rows) != 1 || len(rec.events) != 1 || len(pages) != 1 ||
			pages[0].Data["incident_id"] != rows[0].id || pages[0].Severity != "critical" {
			t.Fatalf("%ds: want one persistent queue and page, got %d/%d", age, len(rows), len(pages))
		}
		inc := onlyLockIncident(t, eng)
		if age == 60 && findBlocker(rows[0].chain, 4281) == nil {
			t.Fatal("normal finding did not enrich the original queue")
		}
		if age < 60 && (len(blockerLinks(inc)) != 0 || inc.RecommendedSQL != "" ||
			inc.RollbackSQL != "" || findBlocker(rows[0].chain, 4281) != nil ||
			!strings.Contains(inc.RootCause, "public.accounts") || !strings.Contains(inc.RootCause, "3") ||
			strings.Contains(inc.RootCause, "4281") || strings.Contains(pages[0].Body, "sample_marker")) {
			t.Fatalf("%ds: expected only table and impact evidence", age)
		}
	}
}
