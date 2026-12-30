package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/change"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/store"
)

type approvalWaitKey struct{}

// Preserve fast 200 responses for existing clients while bounding a browser
// request independently of a multi-hour operation.
func approvalWait(w http.ResponseWriter, r *http.Request) (context.Context, bool) {
	q := r.URL.Query()
	wait := 750 * time.Millisecond
	if q.Has("wait") {
		n, err := strconv.Atoi(q.Get("wait"))
		if err != nil || n < 1 || n > 25 || len(q["wait"]) != 1 {
			denyCode(w, "Use a wait between 1 and 25 seconds.", "invalid_request", 400)
			return nil, false
		}
		wait = time.Duration(n) * time.Second
	}
	return context.WithValue(r.Context(), approvalWaitKey{}, wait), true
}

// This entry point and the approval card use the same authorization view.
func (h *approvalCardHandlers) change(w http.ResponseWriter, r *http.Request) {
	inst, id, ok := h.cardTarget(w, r)
	if !ok {
		return
	}
	reg := bindCardRegistration(inst)
	c, err := store.NewActionStore(inst.Pool).Change(r.Context(), id)
	if !h.current(w, reg) {
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		denyCode(w, "Change not found.", "not_found", 404)
		return
	}
	if err != nil {
		internalError(w, r, "read change status", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	body := changeProgressBody(id, c)
	body["database"] = inst.Name
	jsonResponse(w, body)
}

func changeProgressBody(id int, c store.ChangeProgress) map[string]any {
	b := map[string]any{"id": id, "queue_id": id, "status": c.Status, "title": c.Title,
		"started_at": c.Started, "finished_at": c.Finished, "verification_status": c.Verification,
		"action_log_id": c.ActionID, "failure": nil}
	switch c.Status {
	case "approved":
		b["label"] = "Starts soon"
		if c.Started != nil {
			b["label"], b["status"], b["execution_started"] = "Working", "executing", true
		}
		b["ok"] = true
	case "pending":
		b["label"] = "Waiting for you"
	case "scheduled":
		b["label"] = "Scheduled"
	case "executed":
		b["label"], b["executed"], b["ok"] = "Done", true, true
	case "indeterminate", "executed_but_unrecorded":
		b["label"] = "Check outcome"
		for k, v := range unresolvedActionBody(c.Status) {
			b[k] = v
		}
	default:
		b["label"], b["ok"], b["executed"] = "Did not run", false, false
		b["error"] = "Inspect the execution history before retrying."
	}
	info := change.FromQueue(c.Status, c.Started != nil)
	if c.Status == "executed" && c.Outcome != "" {
		info = change.FromAction(c.Outcome, c.Verdict)
	}
	if c.VerifiedNotNull && c.Code == "" && c.Verdict == "" {
		const verified = "PostgreSQL verified NOT NULL without changing any rows."
		info.Label, info.Text, info.Result = verified, verified, "helped"
	}
	applyChangeState(b, info)
	if c.Code != "" {
		b["failure"] = map[string]string{"code": c.Code, "detail": c.Detail}
		b["error"] = c.Detail
	}
	return b
}

// Only the response has a deadline. The owner retains the reservation and
// every policy, proposal and principal binding until settlement.
func waitForApproved(ctx context.Context, as *store.ActionStore, e *executor.Executor,
	a store.QueuedAction, user int, release func()) map[string]any {
	done := make(chan map[string]any, 1)
	e.StartApproved(ctx, a, user, release,
		func(clean context.Context, run executor.ApprovedRun, err error) {
			done <- approvedResult(clean, as, e, a, run, err)
		})
	var timeout <-chan time.Time
	if wait, ok := ctx.Value(approvalWaitKey{}).(time.Duration); ok {
		// A quick validation still needs the committed receipt, including a
		// specific next step when the table contains a NULL.
		if executor.IsValidationProposal(a) {
			return workingChange(a)
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case body := <-done:
		return body
	case <-timeout:
	case <-ctx.Done():
	}
	return workingChange(a)
}

func workingChange(a store.QueuedAction) map[string]any {
	return changeProgressBody(a.ID, store.ChangeProgress{Status: "approved", Started: a.DecidedAt,
		Title: a.ActionType})
}

func approvedResult(ctx context.Context, as *store.ActionStore, e *executor.Executor,
	a store.QueuedAction, run executor.ApprovedRun, err error) map[string]any {
	if err != nil && executor.RunUncertainty(err) == "" {
		if b := changedDropBody(ctx, as, a, err); b != nil {
			return b
		}
	}
	verification, recordErr := e.CompleteApproved(ctx, a, run, err)
	state := executor.RunUncertainty(err)
	if recordErr != nil {
		slog.Error("record approved change", "queue_id", a.ID, "error", recordErr)
		if state == "" {
			state = "indeterminate"
		}
	}
	if state != "" {
		body := unresolvedActionBody(state)
		body["queue_id"] = a.ID
		return body
	}
	if err != nil {
		return map[string]any{"ok": false, "queue_id": a.ID, "error": store.ChangeFailureReason(err),
			"status": "failed", "executed": false}
	}
	return map[string]any{"ok": true, "queue_id": a.ID, "action_log_id": run.ActionLogID,
		"status": "approved", "executed": true, "verification_status": verification}
}
