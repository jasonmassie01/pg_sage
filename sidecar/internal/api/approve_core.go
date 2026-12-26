package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/approvalcard"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
)

// approvalRefusal is why a queue item was not approved: approveErr is
// the store's single-use refusal, otherwise status and msg describe it.
type approvalRefusal struct {
	status     int
	msg        string
	approveErr error
	// code distinguishes a temporary hold from a superseded question.
	code string
}

// startHold turns a hold of executor.ReadyToStart into a refusal; nil for
// any other error.
func startHold(err error) *approvalRefusal {
	code := executor.StartHoldCode(err)
	if code == "" {
		return nil
	}
	slog.Warn("change held back", "code", code, "error", err)
	msg := executor.ErrStopUnknown.Error()
	switch {
	case errors.Is(err, executor.ErrDDLSlotUnavailable):
		msg = "Another change is running. Try again when it finishes."
	case errors.Is(err, executor.ErrOlderSnapshot):
		msg = executor.ErrOlderSnapshot.Error()
	case errors.Is(err, executor.ErrNoConnections):
		msg = executor.ErrNoConnections.Error()
	}
	return &approvalRefusal{status: http.StatusServiceUnavailable, msg: msg, code: code}
}

func reserveApproval(ctx context.Context, e *executor.Executor, a store.QueuedAction) (
	context.Context, func(), *approvalRefusal) {
	if e == nil || a.Status != "pending" {
		return ctx, func() {}, nil
	}
	reserved, release, err := e.ReserveStart(ctx, a.ProposedSQL)
	if err == nil {
		return reserved, release, nil
	}
	if held := startHold(err); held != nil {
		return ctx, nil, held
	}
	return ctx, nil, &approvalRefusal{status: http.StatusRequestTimeout,
		msg: "Approval cancelled before execution."}
}

func (r *approvalRefusal) write(w http.ResponseWriter, queueID int) {
	if errors.Is(r.approveErr, store.ErrNotPending) {
		r.writeCode(w, queueID)
		return
	}
	if r.approveErr != nil {
		approveFailure(w, queueID, r.approveErr)
		return
	}
	if r.code != "" {
		denyCode(w, r.msg, r.code, r.status)
		return
	}
	deny(w, r.msg, r.status)
}

// approveAndRun approves a ready queue item for a user (single use, the
// user is decided_by) and runs it through the executor: a Sage SRE
// proposal through its action service, every other item through the
// manual path. The browser approval and ChatOps share it.
func approveAndRun(ctx context.Context, as *store.ActionStore, exec *executor.Executor,
	queueID, userID int) (map[string]any, *approvalRefusal) {
	return approveAndRunExpecting(ctx, as, exec, queueID, userID, "")
}

// approveAndRunExpecting is approveAndRun bound to the SQL an approval card
// showed: a non-empty expectSQL must still be the item's proposed SQL when
// it is approved, in the same statement (single use, content match). An
// approval the maintenance window alone withholds is scheduled for the
// next window instead (policy-04).
func approveAndRunExpecting(ctx context.Context, as *store.ActionStore,
	exec *executor.Executor, queueID, userID int,
	expectSQL string) (map[string]any, *approvalRefusal) {
	action, err := as.GetByID(ctx, queueID)
	if err != nil {
		slog.Error("approve action failed", "action_id", queueID, "error", err)
		return nil, &approvalRefusal{status: http.StatusNotFound,
			msg: "failed to approve action"}
	}
	if exec == nil {
		return nil, &approvalRefusal{status: http.StatusConflict,
			msg: "No executor is available. Check this database and review the change again."}
	}
	ctx = store.WithExpectedProposal(ctx, action.ProposalRef())
	ctx, release, held := reserveApproval(ctx, exec, *action)
	if held != nil {
		return nil, held
	}
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	if body, refusal, handled := checkChangeStart(ctx, as, exec, *action, userID, expectSQL); handled {
		return body, refusal
	}
	ctx = store.WithChangeOwner(ctx)
	if expectSQL != "" {
		action, err = as.ApproveExpecting(ctx, queueID, userID, expectSQL)
	} else {
		action, err = as.Approve(ctx, queueID, userID)
	}
	if errors.Is(err, store.ErrOtherChange) {
		return nil, startHold(executor.ErrDDLSlotUnavailable)
	}
	if err != nil {
		return nil, &approvalRefusal{approveErr: err}
	}
	handedOff = true
	return waitForApproved(ctx, as, exec, *action, userID, release), nil
}

// Omit executed when the connection was lost before a definitive reply.
func unresolvedActionBody(state string) map[string]any {
	body := map[string]any{"ok": false, "status": state,
		"error": "Reconcile the execution attempt before retrying."}
	if state == "executed_but_unrecorded" {
		body["executed"] = true
	}
	return body
}

// unresolvedOutcomeText says what an approval whose result is ambiguous
// did, for the chat reply and the PR comment ("" for a definite result).
func unresolvedOutcomeText(body map[string]any) string {
	switch body["status"] {
	case "indeterminate":
		return "the outcome is unknown: the change may have run. Inspect the execution " +
			"attempt before any retry."
	case "executed_but_unrecorded":
		return "the change ran, but its result was not recorded. Reconcile the execution " +
			"attempt before any retry."
	}
	return ""
}

// approvalReadiness evaluates whether an item may be approved now (its
// lifecycle and the policy gate). Without an executor it may.
func approvalReadiness(ctx context.Context, as *store.ActionStore, exec *executor.Executor,
	action store.QueuedAction) (executor.ApprovalReadiness, bool) {
	if exec == nil {
		return executor.ApprovalReadiness{Eligible: true}, true
	}
	evidencePresent := true
	if as != nil {
		present, err := as.FindingEvidencePresent(ctx, action.FindingID)
		if err == nil {
			evidencePresent = present
		}
	}
	readiness := exec.ReviewReadiness(ctx, action, time.Now().UTC(),
		evidencePresent)
	return readiness, readiness.Eligible
}

// markApprovalBlocked records why an item may not be approved now on the
// item. A concurrent approval can consume the evidence before this request
// checks it, either before or after this request read the queue row.
func markApprovalBlocked(ctx context.Context, as *store.ActionStore,
	action store.QueuedAction, readiness executor.ApprovalReadiness) *approvalRefusal {
	if action.Status == "approved" && action.DecidedAt != nil {
		return &approvalRefusal{approveErr: store.ErrNotPending}
	}
	reason := strings.TrimSpace(readiness.DeferReason)
	if reason == "" {
		reason = "action is not eligible for approval"
	}
	status := readinessOutcomeStatus(readiness)
	// A blocked restore or revert card stays pending: nothing would queue it
	// again, and it becomes approvable once the stop is lifted (executor-01,
	// policy-05).
	keep := status == "blocked" &&
		(executor.IsDropRestoreCard(action) || executor.IsRevertCard(action))
	if as != nil && action.Status == "pending" && !keep {
		if err := as.MarkReadinessOutcome(ctx, action.ID, status, reason); err != nil {
			// Only explain a failed guarded write. Never retry it or the approval.
			before := approvalcard.Card{Status: action.Status, ProposedAt: action.ProposedAt,
				ExpiresAt: action.ExpiresAt, Reference: action.ProposalRef()}
			current, readErr := as.GetByID(ctx, action.ID)
			if readErr == nil && decisionSinceCardRead(before, *current) {
				return &approvalRefusal{approveErr: store.ErrNotPending}
			}
			slog.Warn("record blocked approval", "queue_id", action.ID,
				"error", err, "read_error", readErr)
		}
	}
	return &approvalRefusal{status: http.StatusConflict, msg: "action is not eligible: " + reason}
}

// passingHold is the refusal of a hold that somebody lifts later: the stop,
// a stop unread since the start check, or a disabled executor. The question
// stays open, so the same yes works afterwards; nil for any other reason.
func passingHold(readiness executor.ApprovalReadiness) *approvalRefusal {
	switch policy.Reason(readiness.Policy.BlockedReason) {
	case policy.ReasonStopUnknown:
		return startHold(executor.ErrStopUnknown)
	case policy.ReasonEmergencyStop:
		return &approvalRefusal{status: http.StatusConflict, code: "emergency_stop",
			msg: "All changes are stopped on this database, so nothing runs."}
	case policy.ReasonExecutorDisabled:
		return &approvalRefusal{status: http.StatusConflict, code: "executor_disabled",
			msg: "Changes are switched off for this database, so nothing runs."}
	}
	return nil
}

func checkChangeStart(ctx context.Context, as *store.ActionStore, exec *executor.Executor,
	action store.QueuedAction, userID int, expectSQL string) (map[string]any, *approvalRefusal, bool) {
	if refusal := refusedIndexDrop(ctx, as, exec, action); refusal != nil {
		return nil, refusal, true
	}
	if readiness, ok := approvalReadiness(ctx, as, exec, action); !ok {
		if report := readiness.Access; report != nil {
			return nil, &approvalRefusal{status: http.StatusConflict, code: report.Code,
				msg: report.Reason + " " + report.Fix}, true
		}
		if refusal := passingHold(readiness); refusal != nil {
			return nil, refusal, true
		}
		body, refused, handled := scheduleWindowOnly(ctx, as, exec, action, readiness,
			userID, expectSQL)
		if handled {
			return body, refused, true
		}
		return nil, markApprovalBlocked(ctx, as, action, readiness), true
	}
	return nil, nil, false
}
