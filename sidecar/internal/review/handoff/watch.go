package handoff

import (
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge"
)

func (b Brief) watch(until *time.Time, now time.Time) Brief {
	if until != nil && !until.IsZero() {
		if now.After(*until) {
			return b.direct("operator", "inspect", "monitoring", "The watch result is overdue",
				"Inspect the verifier and plan history. No final outcome is recorded.").
				timed("Watch deadline", *until)
		}
		b = b.timed("Watch deadline", *until)
	}
	return b.direct("pg_sage", "observe", "monitoring", "Wait for the automatic check",
		"No action due. pg_sage is measuring the effect. No benefit is proven yet.")
}

func (b Brief) executed(l *bridge.Link, now time.Time) Brief {
	// Manual action receipts can advance after the plan engine has stopped.
	switch l.ActionOutcome {
	case "rolled_back", "reverted":
		return b.reversed()
	case "rolling_back":
		return b.reversing()
	case "rollback_failed":
		return b.failedRollback()
	}
	switch l.StepState {
	case "reverted":
		return b.reversed()
	case "reverting":
		return b.reversing()
	case "executed", "judging":
		if l.Status == "running" && l.Verdict == "" {
			return b.watch(l.WatchUntil, now)
		}
	case "failed":
		if l.Verdict != "" {
			return b.failedRollback()
		}
	}
	if l.Verdict == "regressed" {
		return b.direct("operator", "recover", "settled", "Check recovery from the regression",
			"The change ran and the watch measured harm. Confirm current state before any reversal.")
	}
	if l.Status == "completed" && l.StepState == "kept" {
		switch l.Verdict {
		case "improved":
			return b.direct("none", "none", "settled", "No further action due",
				"The watch measured an improvement for this target. Other workloads may differ.")
		case "no_change":
			return b.direct("none", "none", "settled", "No further action due",
				"The watch found no material change for this target.")
		}
	}
	return b.direct("operator", "verify", "settled", "Check the recorded result",
		"The change ran. Verify the outcome and current object state before closing.")
}

func (b Brief) reversed() Brief {
	return b.direct("operator", "verify", "reverted", "Confirm recovery after reversal",
		"The index was removed. Check query time and peer writes before closing.")
}

func (b Brief) reversing() Brief {
	return b.direct("pg_sage", "observe", "monitoring", "Wait for recovery confirmation",
		"Reversal is in progress. Do not run a second reversal.")
}

func (b Brief) failedRollback() Brief {
	return b.direct("operator", "recover", "settled", "Investigate the failed rollback",
		"Inspect the action and current index before retrying. Recovery is unconfirmed.")
}
