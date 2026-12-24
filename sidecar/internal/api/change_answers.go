package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/store"
)

const answersPath = "/api/v1/databases/{db}/answers"

func changeAnswers(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		name := r.PathValue("db")
		if mgr == nil || name == "" || name == "all" {
			denyCode(w, "Select one registered database.", "unknown_database", 404)
			return
		}
		inst := mgr.GetInstance(name)
		if inst == nil || inst.Pool == nil || inst.Executor == nil {
			denyCode(w, "Select one registered database.", "unknown_database", 404)
			return
		}
		reg := bindCardRegistration(inst)
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if r.Method == http.MethodDelete {
			withdrawAnswer(w, r.WithContext(ctx), mgr, reg)
			return
		}
		items, err := store.ListAnswers(ctx, inst.Pool, name)
		if err != nil {
			internalError(w, r, "listing prior answers", err)
			return
		}
		if !reg.current(mgr) {
			permissionFailure(w, permission.ErrConflict)
			return
		}
		if items == nil {
			items = []store.ChangeAnswer{}
		}
		jsonResponse(w, map[string]any{"database": name, "registration_key": reg.key, "answers": items})
	}
}

func withdrawAnswer(w http.ResponseWriter, r *http.Request, mgr *fleet.DatabaseManager,
	reg cardRegistration) {
	user := UserFromContext(r.Context())
	if user == nil || user.ID <= 0 || (user.Role != "admin" && user.Role != "operator") {
		denyCode(w, "Sign in as an operator.", "human_approval_required", 403)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	values, parseErr := url.ParseQuery(r.URL.RawQuery)
	if err != nil || id <= 0 || parseErr != nil || len(values["registration_key"]) != 1 ||
		reg.key == "" || reg.key != values.Get("registration_key") {
		denyCode(w, "Review the current answers first.", "content_changed", 409)
		return
	}
	err = mgr.WithLifecycle(r.Context(), func(op *fleet.LifecycleMutation) error {
		inst := reg.inst
		_, err := op.ValidateReplacement(inst.Name, inst.Name, inst)
		if err != nil || inst.RegistrationKey() != reg.key {
			return store.ErrAnswer
		}
		return store.WithdrawAnswer(r.Context(), inst.Pool, inst.Name, id, user.ID)
	})
	if errors.Is(err, store.ErrAnswer) {
		denyCode(w, "The database or answer changed. Refresh first.", "content_changed", 409)
		return
	}
	if err != nil {
		internalError(w, r, "withdrawing answer", err)
		return
	}
	reg.inst.Executor.RequestReview()
	jsonResponse(w, map[string]bool{"ok": true})
}

func answerTarget(ctx context.Context, inst *fleet.DatabaseInstance, id int) (store.AnswerTarget, error) {
	var sql, severity, object string
	err := inst.Pool.QueryRow(ctx, `SELECT q.proposed_sql,COALESCE(f.severity,'warning'),
		COALESCE(f.object_identifier,'') FROM sage.action_queue q
		LEFT JOIN sage.findings f ON f.id=q.finding_id WHERE q.id=$1`, id).
		Scan(&sql, &severity, &object)
	if err != nil {
		return store.AnswerTarget{}, fmt.Errorf("read question: %w", err)
	}
	key, err := inst.Executor.AnswerTarget(ctx, sql, severity)
	if err != nil {
		return key, err
	}
	key.Database = inst.Name
	if key.Object == "" {
		key.Object = object
	}
	return key, nil
}

func addAnswerChoices(ctx context.Context, inst *fleet.DatabaseInstance, id int, body map[string]any) {
	if inst.Executor == nil || inst.Executor.PermissionStore() == nil {
		return
	}
	key, err := answerTarget(ctx, inst, id)
	if err != nil {
		body["answers_unavailable"] = true
		return
	}
	body["answers"] = map[string]any{"not_now_hours": key.Hours(),
		"never_available": key.CanDeclineTable(), "object": key.Object, "kind": key.Kind}
}
