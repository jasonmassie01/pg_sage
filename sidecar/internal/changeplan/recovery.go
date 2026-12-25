package changeplan

import (
	"fmt"
	"strconv"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Recovery is a reason to inspect a halted plan, never a request to re-run it.
// Verdict belongs to the step being reversed. An earlier step can have improved
// even when its reversal failed during a walk back to a checkpoint.
type Recovery struct {
	State    StepState `json:"state"`
	Step     int       `json:"step"`
	ActionID string    `json:"action_id,omitempty"`
	Verdict  Outcome   `json:"verdict"`
}

// A failed action step with a verdict records a rollback failure, from the
// verifier or from reverting. A refusal or execution failure has no verdict.
// Never classify or forward free-form step errors.
func haltedRecovery(s Step) *Recovery {
	r := s.Runtime
	if s.Kind != KindAction || r.ResumedAt != nil || r.Verdict == "" {
		return nil
	}
	if r.State != StateFailed && r.State != StateReverted {
		return nil
	}
	return newRecovery(r.State, s.Ordinal, r.ActionLogID, r.Verdict)
}

func newRecovery(state StepState, step int, actionID *int64, verdict Outcome) *Recovery {
	r := &Recovery{State: state, Step: step, Verdict: verdict}
	if actionID != nil && *actionID > 0 {
		r.ActionID = strconv.FormatInt(*actionID, 10)
	}
	return r
}

// Guidance is the same on the Inbox item and on the configured channel.
// A confirmed rollback says nothing about subsequent workload performance.
func (r Recovery) Guidance(planID int64) (title, next string) {
	where := fmt.Sprintf("Plan %d halted at step %d", planID, r.Step)
	if r.ActionID != "" {
		where += " (action #" + r.ActionID + "). "
	} else {
		where += ". The action ID is missing. "
	}
	if r.State == StateFailed {
		return "Rollback unconfirmed", where +
			"Check the action history and live database state before any retry or resume."
	}
	return "Rollback confirmed", where +
		"Check the affected workload against its baseline before resuming."
}

func (e *Engine) recoveryEvent(p Plan, s Step, rec *Recovery) notify.Event {
	title, next := rec.Guidance(p.ID)
	db := e.cfg.Database
	evt := notify.Event{Type: "approval_needed", Severity: "warning",
		Subject: fmt.Sprintf("%s on %s (plan %d)", title, db, p.ID),
		Body:    fmt.Sprintf("%s on %s. %s", title, db, next),
		Data: map[string]any{"database": db, "plan_id": p.ID, "step": rec.Step,
			"verdict": string(rec.Verdict), notify.DataPlanRecovery: string(rec.State)},
		DedupKey: fmt.Sprintf("plan_recovery:%s:%d:%d:%s", db, p.ID, s.ID, rec.State)}
	if rec.ActionID != "" {
		evt.Data["action_id"] = rec.ActionID
	}
	if rec.State == StateFailed {
		evt.Type, evt.Severity = "action_failed", "critical"
		evt.Data[notify.DataRollbackFailed] = true
	}
	return evt
}
