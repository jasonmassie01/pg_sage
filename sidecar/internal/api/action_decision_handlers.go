package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

func fleetApproveActionHandler(
	mgr *fleet.DatabaseManager,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		inst, id, ok := actionInstanceAndID(w, r, mgr)
		if !ok {
			return
		}
		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "authentication required",
				http.StatusUnauthorized)
			return
		}
		body, refused := approveAndRun(r.Context(),
			store.NewActionStore(inst.Pool), inst.Executor, id, user.ID)
		if refused != nil {
			refused.write(w, id)
			return
		}
		body["database"] = inst.Name
		jsonResponse(w, body)
	}
}

func fleetRejectActionHandler(
	mgr *fleet.DatabaseManager,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		inst, id, ok := actionInstanceAndID(w, r, mgr)
		if !ok {
			return
		}
		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "authentication required",
				http.StatusUnauthorized)
			return
		}
		reason, ok := decodeActionReason(w, r)
		if !ok {
			return
		}
		if inst.Executor != nil && inst.Executor.PermissionStore() != nil {
			reg := bindCardRegistration(inst)
			h := approvalCardHandlers{mgr: mgr}
			card, ok := h.pendingCard(w, r, inst, id, "", false)
			if !ok {
				return
			}
			req := rejectionRequest{Reason: reason}
			if err := reg.rejectWithAnswer(r.Context(), mgr, card, user.ID, &req); err != nil {
				rejectionError(w, r, err)
				return
			}
			jsonResponse(w, map[string]any{"ok": true, "queue_id": id, "database": inst.Name,
				"status": "rejected", "answer": req.Answer, "until": req.Until})
			return
		}
		as := store.NewActionStore(inst.Pool)
		err := as.Reject(r.Context(), id, user.ID, reason)
		if err != nil {
			deny(w, "failed to reject action",
				http.StatusNotFound)
			return
		}
		jsonResponse(w, map[string]any{
			"ok":       true,
			"queue_id": id,
			"database": inst.Name,
			"status":   "rejected",
		})
	}
}

// approveActionHandler approves and executes a queued action.
func approveActionHandler(
	as *store.ActionStore, exec *executor.Executor,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			deny(w, "invalid action id", http.StatusBadRequest)
			return
		}
		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "authentication required",
				http.StatusUnauthorized)
			return
		}
		body, refused := approveAndRun(r.Context(), as, exec, id, user.ID)
		if refused != nil {
			refused.write(w, id)
			return
		}
		jsonResponse(w, body)
	}
}

// rejectActionHandler rejects a queued action with a reason.
func rejectActionHandler(
	as *store.ActionStore,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		idStr := r.PathValue("id")
		id, err := strconv.Atoi(idStr)
		if err != nil {
			deny(w, "invalid action id", http.StatusBadRequest)
			return
		}

		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "authentication required",
				http.StatusUnauthorized)
			return
		}

		reason, ok := decodeActionReason(w, r)
		if !ok {
			return
		}

		err = as.Reject(r.Context(), id, user.ID, reason)
		if err != nil {
			slog.Error("reject action failed",
				"action_id", id, "error", err)
			deny(w, "failed to reject action",
				http.StatusNotFound)
			return
		}

		jsonResponse(w, map[string]any{
			"ok":       true,
			"queue_id": id,
			"status":   "rejected",
		})
	}
}

func readinessOutcomeStatus(
	readiness executor.ApprovalReadiness,
) string {
	switch readiness.Lifecycle.State {
	case store.ActionLifecycleExpired:
		return "expired"
	case store.ActionLifecycleResolvedEphemeral:
		return "resolved_ephemeral"
	default:
		return "blocked"
	}
}

func rollbackActionHandler(
	exec *executor.Executor,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "authentication required",
				http.StatusUnauthorized)
			return
		}
		id, ok := actionIDFromPath(w, r)
		if !ok {
			return
		}
		body, ok := decodeRollbackBody(w, r)
		if !ok {
			return
		}
		if err := exec.RollbackAction(
			r.Context(), int64(id), strings.TrimSpace(body.Reason),
		); err != nil {
			deny(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonResponse(w, map[string]any{
			"ok": true, "action_id": id, "status": "rolled_back",
		})
	}
}

// refusedDropAnswer answers an index drop that the catalog did not allow, or
// that was taken back at once (CHG-04), with its code and sentence.
func refusedDropAnswer(w http.ResponseWriter, err error, ctx context.Context,
	exec *executor.Executor, findingID int, sql string) bool {
	var refusal *executor.IndexDropRefusal
	switch {
	case errors.As(err, &refusal):
		if refusal.Code() != "missing_privilege" {
			if err := exec.RecheckDropQuestions(ctx, findingID, sql); err != nil {
				slog.Error("refresh pending index drops", "finding_id", findingID, "error", err)
			}
		}
		denyCode(w, refusal.Error(), refusal.Code(), http.StatusConflict)
	case errors.Is(err, executor.ErrDropUndone):
		denyCode(w, err.Error(), "changed_meanwhile", http.StatusConflict)
	default:
		return false
	}
	return true
}

// manualExecuteHandler triggers manual execution from a finding.
func manualExecuteHandler(
	exec *executor.Executor,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "authentication required",
				http.StatusUnauthorized)
			return
		}

		var body manualExecuteBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			deny(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if body.FindingID == 0 || body.SQL == "" {
			deny(w, "finding_id and sql are required",
				http.StatusBadRequest)
			return
		}

		userID := user.ID
		ctx := executor.WithReviewedSignalGeneration(r.Context(), body.SignalGeneration)
		actionLogID, err := exec.ExecuteFinding(ctx, body.FindingID, body.SQL,
			body.RollbackSQL, &userID)
		if err != nil {
			if writeManualHold(w, err) {
				return
			}
			slog.Error("manual execution failed",
				"finding_id", body.FindingID, "error", err)
			if refusedDropAnswer(w, err, ctx, exec, body.FindingID, body.SQL) {
				return
			}
			if status := executor.ManualExecuteStatus(err); status != 500 {
				deny(w, err.Error(), status)
				return
			}
			deny(w, "execution failed", 500)
			return
		}

		jsonResponse(w, map[string]any{
			"ok":            true,
			"action_log_id": actionLogID,
		})
	}
}

func fleetManualExecuteHandler(
	mgr *fleet.DatabaseManager,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := UserFromContext(r.Context())
		if user == nil {
			deny(w, "authentication required",
				http.StatusUnauthorized)
			return
		}
		body, ok := decodeFleetManualExecute(w, r)
		if !ok {
			return
		}
		inst, err := mgr.ActionTarget(body.Database)
		if errors.Is(err, fleet.ErrObserveOnlyMember) {
			deny(w, err.Error(), http.StatusConflict) // fleetpol-01d
			return
		}
		if err != nil || inst.Executor == nil {
			deny(w, "database action executor not found",
				http.StatusNotFound)
			return
		}
		userID := user.ID
		ctx := executor.WithReviewedSignalGeneration(r.Context(), body.SignalGeneration)
		actionLogID, err := inst.Executor.ExecuteFinding(
			ctx, body.FindingID, body.SQL,
			body.RollbackSQL, &userID,
		)
		if err != nil {
			if writeManualHold(w, err) {
				return
			}
			slog.Error("fleet manual execution failed",
				"database", body.Database,
				"finding_id", body.FindingID, "error", err)
			if !refusedDropAnswer(w, err, ctx, inst.Executor, body.FindingID, body.SQL) {
				deny(w, err.Error(), executor.ManualExecuteStatus(err))
			}
			return
		}
		jsonResponse(w, map[string]any{
			"ok":            true,
			"database":      body.Database,
			"action_log_id": actionLogID,
		})
	}
}

type manualExecuteBody struct {
	SignalGeneration string `json:"signal_generation"`
	FindingID        int    `json:"finding_id"`
	SQL              string `json:"sql"`
	RollbackSQL      string `json:"rollback_sql"`
	Database         string `json:"database"`
}

// decodeFleetManualExecute reads and checks the body: a finding, SQL and
// one named database are required.
func decodeFleetManualExecute(
	w http.ResponseWriter, r *http.Request,
) (manualExecuteBody, bool) {
	var body manualExecuteBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		deny(w, "invalid JSON", http.StatusBadRequest)
		return body, false
	}
	if body.FindingID == 0 || body.SQL == "" {
		deny(w, "finding_id and sql are required",
			http.StatusBadRequest)
		return body, false
	}
	if body.Database == "" || body.Database == "all" {
		deny(w, "database is required",
			http.StatusBadRequest)
		return body, false
	}
	if err := validateDatabaseParam(body.Database); err != nil {
		deny(w, err.Error(), http.StatusBadRequest)
		return body, false
	}
	return body, true
}

func fleetRollbackActionHandler(
	mgr *fleet.DatabaseManager,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := decodeRollbackBody(w, r)
		if !ok {
			return
		}
		inst, id, ok := actionInstanceAndID(w, r, mgr)
		if !ok {
			return
		}
		if err := inst.Executor.RollbackAction(
			r.Context(), int64(id), strings.TrimSpace(body.Reason),
		); err != nil {
			deny(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonResponse(w, map[string]any{
			"ok": true, "queue_id": id, "database": inst.Name,
			"status": "rolled_back",
		})
	}
}

func actionInstanceAndID(
	w http.ResponseWriter, r *http.Request,
	mgr *fleet.DatabaseManager,
) (*fleet.DatabaseInstance, int, bool) {
	id, ok := actionIDFromPath(w, r)
	if !ok {
		return nil, 0, false
	}
	dbName, ok := readDatabaseParam(w, r)
	if !ok {
		return nil, 0, false
	}
	if dbName == "" || dbName == "all" {
		deny(w, "database is required",
			http.StatusBadRequest)
		return nil, 0, false
	}
	inst := mgr.GetInstance(dbName)
	if inst == nil || inst.Pool == nil || inst.Executor == nil {
		deny(w, "database action executor not found",
			http.StatusNotFound)
		return nil, 0, false
	}
	return inst, id, true
}

func actionIDFromPath(
	w http.ResponseWriter, r *http.Request,
) (int, bool) {
	idStr := r.PathValue("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		deny(w, "invalid action id", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

func decodeActionReason(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Reason string `json:"reason"`
	}
	if decErr := json.NewDecoder(r.Body).Decode(&body); decErr != nil {
		deny(w, "invalid JSON", http.StatusBadRequest)
		return "", false
	}
	body.Reason = strings.TrimSpace(body.Reason)
	if body.Reason == "" {
		deny(w, "reason is required", http.StatusBadRequest)
		return "", false
	}
	return body.Reason, true
}

func writeManualHold(w http.ResponseWriter, err error) bool {
	if state := executor.AmbiguousStatus(err); state != "" {
		writeJSONStatus(w, http.StatusConflict, unresolvedActionBody(state))
		return true
	}
	if held := startHold(err); held != nil {
		held.write(w, 0)
		return true
	}
	return false
}
