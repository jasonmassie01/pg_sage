package rca

import (
	"fmt"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// A recent collector sample supplies history only. A fresh read still has to
// see that exact query. The catalog and recovery tests cover I/O and persistence.
func TestOnCallQueryHistory(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	start := now.Add(-31 * time.Minute).Truncate(time.Microsecond)
	s := quietSnapshot()
	s.CollectedAt = now.Add(-time.Minute)
	s.System.LongWorkKnown = true
	s.Queries = []collector.QueryStats{{QueryID: 81, Calls: 42, MeanExecTime: 330}}
	s.System.LongWork = []collector.LongWork{{PID: 271, Started: start, QueryID: 81, App: "etl"}}
	w := BacklogWatch{Snapshot: s, Config: &config.Config{}}
	live := backlogSample{pid: 271, started: start.UnixMicro(), seconds: 1799}
	check := func(want bool) {
		t.Helper()
		q, _ := w.group([]backlogSample{{}, live}, now)
		m := q.bySubject[fmt.Sprintf("query:271:%d", start.UnixMicro())]
		if q.Active != want || m.Active != want || m.Known != want || m.Signal != "long_query" {
			t.Fatalf("expected active=%v, got %+v", want, m)
		}
	}
	check(false)
	live.seconds++
	check(true)
	s.System.LongWork[0].Started = start.Add(time.Microsecond)
	check(false)
	s.System.LongWork[0].Started = start
	s.System.LongWorkKnown = false
	check(false)
	s.System.LongWorkKnown = true
	s.CollectedAt = now.Add(-10 * time.Minute)
	check(false)
	s.CollectedAt = now
	s.Queries[0].MeanExecTime = 800000
	live.seconds = 7950
	check(false)
	live.seconds = 8000
	check(true)
	w.Config.Runaway.SafePatterns = []string{"ETL"}
	check(false)
}

func TestOnCallHistoryDisappears(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	w := BacklogWatch{Config: &config.Config{}}
	live := backlogSample{pid: 271, started: 90, seconds: 2200}
	old := Incident{SignalIDs: []string{"long_query"}, AffectedObjects: []string{"query:271:90"}}
	for _, sample := range [][]backlogSample{{{}, live}, {{}}} {
		q, _ := w.group(sample, now)
		ms := q.Changes([]Incident{old})
		if len(ms) != 1 || ms[0].Subject != "query:271:90" || ms[0].Active ||
			ms[0].Known != (len(sample) == 1) {
			t.Fatalf("only a complete live absence can count as recovery: %+v", ms)
		}
	}
}

// Missing duration history differs from missing application identity.
// A configured watcher cannot rule out exclusions using a PID alone.
func TestOnCallNoDurationHistory(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	start := now.Add(-2 * time.Hour).Truncate(time.Microsecond)
	live := backlogSample{pid: 101, started: start.UnixMicro(), seconds: 7200}
	w := BacklogWatch{Config: &config.Config{}}
	check := func(want bool) {
		t.Helper()
		q, _ := w.group([]backlogSample{{}, live}, now)
		if q.Active != want || len(q.bySubject) != 1 {
			t.Fatalf("live work at %ds: %+v", live.seconds, q)
		}
	}
	check(false)
	s := quietSnapshot()
	s.CollectedAt = now
	s.System.LongWorkKnown = true
	s.System.LongWork = []collector.LongWork{{PID: 101, Started: start, App: "warehouse"}}
	w.Snapshot = s
	check(true)
	live.seconds--
	check(false)
	w.Config.Runaway.Enabled = true
	w.Config.Runaway.Policies = []config.RunawayPolicy{{MaxDurationMinutes: 20}}
	live.seconds = 1200
	check(true)
	live.seconds--
	check(false)
	w.Config.Analyzer.LockChain.SafePatterns = []string{"warehouse"}
	live.seconds = 7300
	check(false)
}

// A fresh activity row can identify work absent from an earlier collector batch.
// Never infer an app, the current age or a duration from the PID alone.
func TestOnCallCurrentClient(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	s := quietSnapshot()
	s.CollectedAt = now.Add(-10 * time.Second)
	s.System.LongWorkKnown = true
	s.Queries = []collector.QueryStats{{QueryID: 39, Calls: 12, MeanExecTime: 241}}
	cfg := &config.Config{}
	cfg.Analyzer.LockChain.SafePatterns = []string{"nightly"}
	w := BacklogWatch{Snapshot: s, Config: cfg}
	app := "report"
	row := backlogSample{pid: 731, started: now.Add(-time.Hour).UnixMicro(),
		seconds: 1800, application: &app, queryID: 39}
	check := func(want bool) {
		t.Helper()
		q, _ := w.group([]backlogSample{{}, row}, now)
		if q.Active != want || len(q.bySubject) != 1 {
			t.Fatalf("client duration %ds, want active=%t", row.seconds, want)
		}
	}
	check(true)
	row.queryID++
	check(false)
	row.seconds = 7200
	check(true)
	app = "Nightly Report"
	check(false)
	app = ""
	check(true)
	row.application = nil
	check(false)
	row.application = &app
	row.started = 0
	check(false)
}
