package handoff

import (
	"encoding/json"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Recover the status of the latest clone request only. A reservation with no
// returned receipt is inconclusive, even when a cancellation stopped the run.
// Live providers have at most two minutes plus thirty seconds for cleanup.
func cloneCheck(v *coordinator.View, now time.Time) string {
	var requested, result *coordinator.Stage
	for i := range v.Stages {
		s := &v.Stages[i]
		switch s.Name {
		case "experiment_requested":
			if s.State == "done" && (requested == nil || s.Attempt > requested.Attempt) {
				requested = s
			}
		case "experiment":
			if s.State != "skipped" && (result == nil || s.Attempt > result.Attempt) {
				result = s
			}
		}
	}
	const inspect = "Confirm clone cleanup in the provider and check the receipt"
	if requested != nil && (result == nil || requested.Attempt > result.Attempt) {
		if v.State == "investigating" && requested.Attempt == v.Revision &&
			!requested.StartedAt.IsZero() && now.Sub(requested.StartedAt) < 3*time.Minute {
			return ""
		}
		return inspect + " before starting another experiment. The result is missing."
	}
	if result == nil {
		return ""
	}
	return cloneResult(result, inspect, requested != nil)
}

func cloneResult(s *coordinator.Stage, inspect string, requested bool) string {
	var x struct {
		Cleaned    bool   `json:"cleaned"`
		ReceiptID  int64  `json:"receipt_id"`
		CloneState string `json:"clone_state"`
		Error      string `json:"error_class"`
	}
	if err := json.Unmarshal(s.Output, &x); err != nil {
		if requested {
			return inspect + ". The saved result is unreadable."
		}
		return ""
	}
	switch {
	case x.Cleaned && (x.CloneState == "" || x.CloneState == "cleaned"):
		return ""
	case x.ReceiptID > 0:
		return inspect + " #" + decimal(x.ReceiptID) + " before any new experiment."
	case x.Error == "missing_result" || x.CloneState == "check_receipt":
		return inspect + " before any new experiment."
	}
	return ""
}

func (b Brief) withClone(v *coordinator.View, now time.Time) Brief {
	if v == nil || b.RunID == "" {
		return b
	}
	check := cloneCheck(v, now)
	if check == "" {
		return b
	}
	// Keep time-critical production recovery or an already running watch first.
	if b.ActionID != "" && b.Task != "none" || b.Change == "unknown" {
		b.Detail += " Administrator follow-up. " + check
		return b
	}
	return b.direct("admin", "inspect", b.Change, "Check clone cleanup", check)
}
