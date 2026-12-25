package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/store"
)

// Read the live catalog before recording a yes. A temporary read failure
// must neither approve the change nor discard the question.
func refusedIndexDrop(ctx context.Context, as *store.ActionStore,
	exec *executor.Executor, a store.QueuedAction) *approvalRefusal {
	err := exec.CheckQueuedIndexDrop(ctx, a)
	if err == nil {
		return nil
	}
	var refusal *executor.IndexDropRefusal
	if !errors.As(err, &refusal) {
		slog.Warn("check index drop before approval", "queue_id", a.ID, "error", err)
		return &approvalRefusal{status: http.StatusServiceUnavailable, code: "check_unavailable",
			msg: "pg_sage could not check the index. Try again when the database is available."}
	}
	if refusal.Code() != "missing_privilege" {
		if err := as.SupersedeDropQuestion(ctx, a); err != nil {
			return &approvalRefusal{approveErr: err}
		}
	}
	return &approvalRefusal{status: http.StatusConflict, code: refusal.Code(), msg: refusal.Error()}
}

// Once approved, distinguish a catalog change from an ordinary execution
// failure. When the copy disappeared during the drop the executed receipt
// and recovery record remain the source of truth.
func changedDropBody(ctx context.Context, as *store.ActionStore, a store.QueuedAction,
	err error) map[string]any {
	var refusal *executor.IndexDropRefusal
	message := err.Error()
	switch {
	case errors.As(err, &refusal):
		message = refusal.Error()
		if err := as.SupersedeDropQuestion(context.WithoutCancel(ctx), a); err != nil {
			slog.Error("retire changed index drop", "queue_id", a.ID, "error", err)
		}
	case errors.Is(err, executor.ErrDropUndone):
	default:
		return nil
	}
	return map[string]any{"ok": false, "queue_id": a.ID, "error": message,
		"code": "changed_meanwhile", "status": "failed", "executed": false}
}
