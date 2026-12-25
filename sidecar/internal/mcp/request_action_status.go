package mcp

import "strconv"

// Recovery and conflicting action receipts already need a person's attention.
// Do not wait for a second event before telling the caller about them.
func (r RequestRecord) returnImmediately() bool {
	return r.Final || r.Recovery != nil || r.ActionOutcome != "" || r.MultipleActions
}

// A later reversal supersedes the queue's original verification. Forward only
// known outcome codes, never free-form action SQL, logs or rollback reasons.
func withActionStatus(r RequestRecord, actionID int64, outcome string) RequestRecord {
	if actionID <= 0 {
		return r
	}
	switch outcome {
	case "rolled_back", "reverted", "already_restored":
		r.State, r.Final = "rolled_back", true
		r.Outcome = "Recorded as restored. Check the affected workload against its baseline."
	case "rollback_failed":
		r.State, r.Final = "failed", true
		r.Outcome = "Rollback failed. Recovery is unconfirmed. Check the action history " +
			"and live database state before any retry."
	case "rolling_back", "rollback_skipped", "rollback_withheld":
		r.State, r.Final = stateUnknown, false
		r.Outcome = "Recovery is unconfirmed. Inspect the action and live database " +
			"state before any retry."
	case "failed":
		r.State, r.Final = "failed", true
		r.Outcome = "The change failed. Check the action history."
	default:
		return r
	}
	r.ActionID, r.ActionOutcome = strconv.FormatInt(actionID, 10), outcome
	return r
}
