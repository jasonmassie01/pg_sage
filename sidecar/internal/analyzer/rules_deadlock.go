package analyzer

import (
	"fmt"
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

func deadlocksKnown(s, _ *collector.Snapshot) bool { return s.System.DeadlocksKnown }
func longWorkKnown(s, _ *collector.Snapshot) bool  { return s.System.LongWorkKnown }

func ruleDeadlocks(s, _ *collector.Snapshot, _ *config.Config, _ *RuleExtras) []Finding {
	n := s.System.DeadlocksDay
	if n < 5 {
		return nil
	}
	return []Finding{{Category: "deadlocks", Severity: "warning", ObjectType: "database",
		ObjectIdentifier: "deadlocks", Title: fmt.Sprintf("%d transactions failed in deadlocks", n),
		Detail: map[string]any{"observed_deadlocks": n, "window_hours": 24},
		Recommendation: "Review the deadlock entries in the server log. Have the apps lock rows " +
			"in the same order and retry aborted transactions."}}
}

func longWorkThreshold(s *collector.Snapshot, id int64, cfg *config.Config) float64 {
	if cfg != nil && cfg.Runaway.Enabled {
		for _, p := range cfg.Runaway.Policies {
			if p.MaxDurationMinutes > 0 {
				return float64(p.MaxDurationMinutes) * 60
			}
		}
	}
	if id != 0 {
		for _, q := range s.Queries {
			if q.QueryID == id && q.Calls > 0 && q.MeanExecTime > 0 &&
				!math.IsNaN(q.MeanExecTime) && !math.IsInf(q.MeanExecTime, 0) {
				return max(1800, q.MeanExecTime*.01)
			}
		}
	}
	return 7200
}

// LongWorkDue keeps the fast incident poll and the regular finding on the same clock.
func LongWorkDue(s *collector.Snapshot, cfg *config.Config, w collector.LongWork) bool {
	if w.PID <= 0 || w.Started.IsZero() || s == nil {
		return false
	}
	var protected []string
	if cfg != nil {
		protected = append(protected, cfg.Runaway.SafePatterns...)
		protected = append(protected, cfg.Analyzer.LockChain.SafePatterns...)
	}
	return !isSafeProcess(w.App, w.PID, 0, protected) &&
		float64(w.Seconds) >= longWorkThreshold(s, w.QueryID, cfg)
}

func ruleLongWork(s, _ *collector.Snapshot, cfg *config.Config, _ *RuleExtras) []Finding {
	var out []Finding
	for _, w := range s.System.LongWork {
		if !LongWorkDue(s, cfg, w) {
			continue
		}
		app := w.App
		if app == "" {
			app = "An application"
		}
		out = append(out, Finding{Category: "long_query", Severity: "info", ObjectType: "query",
			ObjectIdentifier: fmt.Sprintf("%d/%d", w.PID, w.Started.UnixMicro()),
			Title: fmt.Sprintf("%s has worked on one statement for %s", app,
				(time.Duration(w.Seconds) * time.Second).Round(time.Minute)),
			Detail:         map[string]any{"query_id": w.QueryID, "started": w.Started, "seconds": w.Seconds},
			Recommendation: "Check with the app owner whether the operation is still expected."})
	}
	return out
}
