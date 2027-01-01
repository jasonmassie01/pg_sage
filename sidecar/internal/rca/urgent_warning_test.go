package rca

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/signalid"
)

func urgentLogWarning(id, db string) *Signal {
	m := map[string]any{"database": db}
	if id == signalid.LogReplicationSlotInactive {
		m["slot_name"] = "orders_feed"
		m["message"] = `invalidating obsolete replication slot "orders_feed"`
	} else {
		m["sql_state"] = "57014"
		m["message"] = "canceling statement due to statement timeout"
	}
	return &Signal{ID: id, Severity: "warning", Metrics: m, FiredAt: time.Now()}
}

func TestUrgentLogFiltersAndCounts(t *testing.T) {
	for _, id := range []string{signalid.LogStatementTimeout, signalid.LogReplicationSlotInactive} {
		eng := testEngine()
		eng.WithLogDatabase("billing")
		old := urgentLogWarning(id, "billing")
		old.FiredAt = old.FiredAt.Add(-time.Hour)
		info := urgentLogWarning(id, "billing")
		info.Severity = "info"
		bad := []*Signal{nil, old, info, urgentLogWarning(id, "other"), lockTimeoutSignal()}
		if got := eng.ObserveLogSignals(t.Context(), bad); len(got) != 0 {
			t.Fatalf("%s opened a filtered incident: %+v", id, got)
		}
		s := urgentLogWarning(id, "billing")
		first := eng.ObserveLogSignals(t.Context(), []*Signal{s, s})
		again := eng.ObserveLogSignals(t.Context(), []*Signal{s})
		if len(first) != 1 || len(again) != 1 || first[0].ID != again[0].ID ||
			again[0].OccurrenceCount != 1 || again[0].Severity != "warning" ||
			len(again[0].SignalIDs) != 1 || again[0].SignalIDs[0] != id {
			t.Fatalf("%s repeated in one window: %+v, %+v", id, first, again)
		}
		eng.Analyze(quietSnapshot(), quietSnapshot(), testConfig(), nil)
		next := eng.ObserveLogSignals(t.Context(), []*Signal{urgentLogWarning(id, "billing")})
		if len(next) != 1 || next[0].ID != first[0].ID || next[0].OccurrenceCount != 2 {
			t.Fatalf("%s lost next-cycle occurrence: %+v", id, next)
		}
	}
}

func TestUrgentLogWarningRetriesWithoutAnotherSignal(t *testing.T) {
	src := &fakeCriticalSource{}
	lt, _ := newTestLogTicker(src, time.Second)
	src.push(urgentLogWarning(signalid.LogStatementTimeout, "app"))
	failure := errors.New("temporary storage failure")
	calls := 0
	lt.persist = func(context.Context) error {
		calls++
		if calls == 1 {
			return failure
		}
		return nil
	}
	if err := lt.Tick(t.Context()); !errors.Is(err, failure) || !lt.retry {
		t.Fatalf("failed write lost retry state: %v", err)
	}
	if err := lt.Tick(t.Context()); err != nil || calls != 2 || lt.retry {
		t.Fatalf("quiet retry error %v, attempts %d, pending %v", err, calls, lt.retry)
	}
}

func TestUrgentLogWarningsPersistBeforeAnalyzerCycle(t *testing.T) {
	for id, cause := range map[string]string{
		signalid.LogStatementTimeout:        "Statement timeout",
		signalid.LogReplicationSlotInactive: "orders_feed",
	} {
		t.Run(id, func(t *testing.T) { checkUrgentLogLifecycle(t, id, cause) })
	}
}

func checkUrgentLogLifecycle(t *testing.T, id, cause string) {
	t.Helper()
	pool, ctx := lifecycleDB(t)
	eng, db := lifecycleEngine(t, pool)
	// The incident label is unique per subtest. Logs use PostgreSQL's datname.
	var actual string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil {
		t.Fatalf("identify the database emitting the log: %v", err)
	}
	rec := &recordingDispatcher{}
	eng.WithDispatcher(rec)
	src := &fakeCriticalSource{}
	tick := NewLogSignalTicker(eng, pool, src, 5*time.Second, func(string, string, ...any) {})
	for i := 0; i < 2; i++ {
		src.push(urgentLogWarning(id, actual))
		if err := tick.Tick(ctx); err != nil {
			t.Fatalf("%s tick %d: %v", id, i, err)
		}
		rows := incidentRows(t, ctx, pool, db)
		pages := rec.byType("incident_detected")
		active := eng.ActiveIncidents()
		if len(rows) != 1 || rows[0].resolvedAt != nil || len(pages) != 1 ||
			pages[0].Data["incident_id"] != rows[0].id || pages[0].Severity != "warning" ||
			len(active) != 1 || !strings.Contains(active[0].RootCause, cause) {
			t.Fatalf("tick %d: rows=%d pages=%d active=%+v", i, len(rows), len(pages), active)
		}
	}
}
