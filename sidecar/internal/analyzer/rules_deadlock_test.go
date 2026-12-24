package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

func TestDeadlockThreshold(t *testing.T) {
	s := new(collector.Snapshot)
	for n := int64(0); n <= 6; n++ {
		s.System.DeadlocksDay = n
		rows := ruleDeadlocks(s, nil, nil, nil)
		if (len(rows) == 1) != (n >= 5) {
			t.Fatal(n, rows)
		}
		if len(rows) == 1 && (rows[0].Category != "deadlocks" || rows[0].Severity != "warning") {
			t.Fatal(rows)
		}
	}
}

func TestLongWorkWithoutRunawayAutomation(t *testing.T) {
	s := &collector.Snapshot{Queries: []collector.QueryStats{{QueryID: 12, Calls: 30, MeanExecTime: 2000}}}
	cfg := config.DefaultConfig()
	w := collector.LongWork{PID: 17, QueryID: 12, App: "shop", Started: time.Now()}
	for _, tc := range []struct {
		minutes int
		query   int64
		app     string
		want    bool
	}{
		{29, 12, "shop", false}, {30, 12, "shop", true}, {31, 12, "shop", true},
		{31, 0, "shop", false}, {119, 0, "shop", false}, {120, 0, "shop", true},
		{180, 0, "pg_dump", false}, {180, 12, "pg_basebackup", false},
	} {
		w.QueryID = tc.query
		w.App = tc.app
		w.Seconds = tc.minutes * 60
		s.System.LongWork = []collector.LongWork{w}
		rows := ruleLongWork(s, nil, cfg, nil)
		if (len(rows) == 1) != tc.want {
			t.Fatal(tc, rows)
		}
		if len(rows) == 1 && (rows[0].Category != "long_query" || rows[0].Severity != "info") {
			t.Fatal(rows)
		}
	}
}
