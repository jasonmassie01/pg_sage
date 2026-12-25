// Package change separates the fact that PostgreSQL applied a change
// from the independent question of whether it helped.
package change

type Info struct {
	Run     string `json:"run_state"`
	Result  string `json:"result_state"`
	Label   string `json:"label"`
	Text    string `json:"result_text"`
	InPlace bool   `json:"-"`
	Final   bool   `json:"-"`
}

func (i Info) CanUndo() bool { return i.InPlace && i.Run == "done" && i.Label != "Working" }

var (
	unknown = Info{"unknown", "none", "Needs a look",
		"Check the execution history and the target before trying again.", false, false}
	checking = Info{"done", "checking", "Done, checking that it helps",
		"pg_sage is checking the effect.", true, false}
	inconclusive = Info{"done", "not_measurable", "Done, cannot be measured",
		"The change ran. There is too little evidence to tell if it helped.", true, true}
	undoFailed = Info{"done", "undo_failed", "Needs a look",
		"The change is still in place. Check the reason before trying to undo it.", true, true}
	failed = Info{"failed", "none", "Did not run", "The change failed. Check the error.", false, true}
)

func FromAction(outcome, verdict string) Info {
	switch outcome {
	case "success":
		return measured(verdict)
	case "unverifiable", "verification_expired":
		return inconclusive
	case "pending", "monitoring", "interrupted":
		return checking
	case "applied_pending_restart":
		return Info{"done", "checking", "Saved", "PostgreSQL needs a restart for this to take effect.", true, false}
	case "rolling_back":
		return Info{"done", "checking", "Working", "pg_sage is undoing the change.", true, false}
	case "rolled_back", "reverted", "already_restored":
		return Info{"done", "undone", "Undone", "The change is no longer in place.", false, true}
	case "rollback_failed", "rollback_skipped", "rollback_withheld":
		return undoFailed
	case "failed":
		return failed
	case "partial":
		return Info{"unknown", "none", "Partly done",
			"Only part of this change ran. Review the remaining steps.", true, false}
	default:
		return unknown
	}
}

func measured(verdict string) Info {
	switch verdict {
	case "pending":
		return checking
	case "improved":
		return Info{"done", "helped", "Done, it helped",
			"The measurement showed an improvement.", true, true}
	case "neutral":
		return Info{"done", "no_clear_effect", "Done, no clear effect",
			"The measurement showed no clear change.", true, true}
	case "regressed":
		return undoFailed
	default:
		return inconclusive
	}
}

func FromQueue(status string, started bool) Info {
	switch status {
	case "pending":
		return Info{"waiting", "none", "Waiting for you",
			"Review this change before it can run.", false, false}
	case "approved":
		if started {
			return Info{"running", "none", "Working", "A worker is running the change.", false, false}
		}
		return Info{"scheduled", "none", "Starts soon", "Waiting for a worker.", false, false}
	case "scheduled":
		return Info{"scheduled", "none", "Scheduled",
			"Waiting for the next allowed time.", false, false}
	case "executed":
		return Info{"done", "none", "Done", "The change ran.", false, true}
	case "failed":
		return failed
	case "rejected", "expired", "superseded", "blocked", "resolved_ephemeral":
		return Info{"cancelled", "none", "Did not run", "The question was closed.", false, true}
	default:
		return unknown
	}
}
