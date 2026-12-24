package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/executor"
)

// The agent kill switch, freeze and unfreeze (spec §6.10, §8.3):
//   - POST /api/v1/agents/kill (admin) {scope, id?, reason} → 200 with the
//     per-database report;
//   - POST /api/v1/agents/kill/release (admin) {scope, database?, reason, review_key}
//     lifts a fleet or database flag → 202 (two admins);
//   - POST /api/v1/agents/{id}/freeze (operator) {reason} → 200;
//   - POST /api/v1/agents/{id}/unfreeze (admin) {reason, review_key} → 202, pending
//     until a second admin repeats it after a kill;
//   - GET /api/v1/agents/freezes (operator) → 200 with the open freezes,
//     fleet first, each with its pending release (at most 200, agentgov-07).
//
// Kill and freeze are narrowing: they work under the emergency stop and at
// every trust level. The actor is always the session user. Without a
// control database or databases the routes answer 503.

// AgentKillSwitch is the kill switch (*agentguard.Switch).
type AgentKillSwitch interface {
	Kill(context.Context, agentguard.KillRequest) (agentguard.KillReport, error)
	Freeze(context.Context, agentguard.FreezeRequest) (agentguard.KillReport, error)
	Unfreeze(context.Context, agentguard.UnfreezeRequest) (agentguard.UnfreezeResult, error)
	Release(context.Context, agentguard.ReleaseRequest) (agentguard.UnfreezeResult, error)
	OpenFreezes(context.Context) (agentguard.FreezeList, error)
	OpenFreeze(context.Context, string, string) (agentguard.FreezeList, error)
}

const maxAgentKillBody = 4 << 10

func registerAgentKillRoutes(mux *http.ServeMux, sw AgentKillSwitch, users ...*pgxpool.Pool) {
	h := agentKillHandlers{sw: sw}
	if len(users) > 0 {
		h.users = users[0]
	}
	route(mux, "POST /api/v1/agents/kill", gateAdmin, http.HandlerFunc(h.kill))
	route(mux, "POST /api/v1/agents/kill/release", gateAdmin, http.HandlerFunc(h.release))
	route(mux, "POST /api/v1/agents/{id}/freeze", gateOperator, http.HandlerFunc(h.freeze))
	route(mux, "POST /api/v1/agents/{id}/unfreeze", gateAdmin, http.HandlerFunc(h.unfreeze))
	route(mux, "GET /api/v1/agents/freezes", gateOperator, http.HandlerFunc(h.freezes))
}

type agentKillHandlers struct {
	sw    AgentKillSwitch
	users *pgxpool.Pool
}

func (h agentKillHandlers) session(r *http.Request) *agentguard.ReleaseSession {
	session := &agentguard.ReleaseSession{Users: h.users}
	if user := UserFromContext(r.Context()); user != nil {
		session.CreatedAt = user.CreatedAt
	}
	return session
}

// available answers 503 without a switch; false means the answer is sent.
func (h agentKillHandlers) available(w http.ResponseWriter) bool {
	if h.sw != nil {
		return true
	}
	denyCode(w, noKillControl, "unavailable", http.StatusServiceUnavailable)
	return false
}

// noKillControl answers both ways a sidecar can lack the kill switch's
// control database: no switch at all, or a switch whose store has no pool.
const noKillControl = "Agent stop is unavailable. " + agentControlHelp

const agentControlHelp = "Check the sign-in database by default, the meta database " +
	"in meta mode, or the configured agents.control_database. Restore the connection and retry."

// decode reads a strict JSON body into v; false means the answer is sent.
func (h agentKillHandlers) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if !h.available(w) {
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAgentKillBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		denyCode(w, "malformed body: "+err.Error(), "invalid_arguments",
			http.StatusUnprocessableEntity)
		return false
	}
	return true
}

func (h agentKillHandlers) kill(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scope  string `json:"scope"`
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}
	if !h.decode(w, r, &body) {
		return
	}
	rep, err := h.sw.Kill(r.Context(), agentguard.KillRequest{
		Scope: agentguard.KillScope(body.Scope), ID: body.ID, Reason: body.Reason,
		Actor: authenticatedActor(r)})
	if err != nil {
		writeAgentKillError(w, r, err)
		return
	}
	jsonResponse(w, rep)
}

func (h agentKillHandlers) freeze(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	if !h.decode(w, r, &body) {
		return
	}
	rep, err := h.sw.Freeze(r.Context(), agentguard.FreezeRequest{
		PrincipalID: r.PathValue("id"), Reason: body.Reason, Actor: authenticatedActor(r)})
	if err != nil {
		writeAgentKillError(w, r, err)
		return
	}
	jsonResponse(w, rep)
}

func (h agentKillHandlers) unfreeze(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason    string          `json:"reason"`
		ReviewKey json.RawMessage `json:"review_key"`
	}
	if !h.decodeReview(w, r, &body) {
		return
	}
	req := agentguard.UnfreezeRequest{Session: h.session(r), PrincipalID: r.PathValue("id"),
		Actor: authenticatedActor(r), ActorUserID: sessionUserID(r), Reason: body.Reason,
		ReviewKey: reviewKey(body.ReviewKey)}
	if err := req.Validate(); err != nil {
		writeUnfreeze(w, r, agentguard.UnfreezeResult{}, err)
		return
	}
	if !agentguard.ValidReviewKey(req.ReviewKey) {
		reviewChanged(w)
		return
	}
	res, err := h.sw.Unfreeze(r.Context(), req)
	writeUnfreeze(w, r, res, err)
}

func (h agentKillHandlers) release(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scope     string          `json:"scope"`
		Database  string          `json:"database"`
		Reason    string          `json:"reason"`
		ReviewKey json.RawMessage `json:"review_key"`
	}
	if !h.decodeReview(w, r, &body) {
		return
	}
	req := agentguard.ReleaseRequest{Session: h.session(r), Scope: agentguard.KillScope(body.Scope),
		Database: body.Database, Reason: body.Reason, Actor: authenticatedActor(r),
		ActorUserID: sessionUserID(r), ReviewKey: reviewKey(body.ReviewKey)}
	if err := req.Validate(); err != nil {
		writeUnfreeze(w, r, agentguard.UnfreezeResult{}, err)
		return
	}
	if !agentguard.ValidReviewKey(req.ReviewKey) {
		reviewChanged(w)
		return
	}
	res, err := h.sw.Release(r.Context(), req)
	writeUnfreeze(w, r, res, err)
}

// freezes lists the open freezes; an empty list is [], never null.
func (h agentKillHandlers) freezes(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	list, err, valid := h.readFreezes(w, r)
	if !valid {
		return
	}
	if err != nil {
		writeAgentKillError(w, r, err)
		return
	}
	if list.Items == nil {
		list.Items = []agentguard.ListedFreeze{}
	}
	jsonResponse(w, list)
}

func sessionUserID(r *http.Request) int {
	if u := UserFromContext(r.Context()); u != nil {
		return u.ID
	}
	return 0
}

// writeUnfreeze answers 202: applied, or pending a second admin.
func writeUnfreeze(w http.ResponseWriter, r *http.Request, res agentguard.UnfreezeResult,
	err error) {
	if res.Unresolved {
		message := "Release unconfirmed. Keep access blocked and review the freeze and action logs."
		if res.Recontained {
			message = "Release could not be confirmed. Containment restored. Start a fresh review."
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": message, "code": "unfreeze_unresolved", "unresolved": true,
			"applied": false, "pending": false, "request_id": res.RequestID,
			"recontained": res.Recontained, "affected_clusters": len(res.Clusters),
		})
		return
	}
	if errors.Is(err, agentguard.ErrReviewChanged) {
		reviewChanged(w)
		return
	}
	if errors.Is(err, agentguard.ErrReleaseVerification) {
		denyCode(w, "Cannot verify admin access. Keep the freeze and retry the review.",
			"unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		writeAgentKillError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(res)
}

func writeAgentKillError(w http.ResponseWriter, r *http.Request, err error) {
	var withheld *executor.WithheldError
	switch {
	case errors.As(err, &withheld):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"verdict": "blocked",
			"reason_code": withheld.Decision.BlockedReason, "error": err.Error()})
	case errors.Is(err, agentguard.ErrInvalid):
		denyCode(w, err.Error(), "invalid_arguments", http.StatusUnprocessableEntity)
	case errors.Is(err, agentguard.ErrNotFound):
		denyCode(w, err.Error(), "not_found", http.StatusNotFound)
	case errors.Is(err, agentguard.ErrUnavailable) &&
		err.Error() == agentguard.ErrUnavailable.Error(): // no control database at all
		denyCode(w, noKillControl, "unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, agentguard.ErrUnavailable),
		errors.Is(err, agentguard.ErrEncryptionKeyRequired):
		denyCode(w, err.Error(), "unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, agentguard.ErrNotFrozen):
		denyCode(w, err.Error(), "not_frozen", http.StatusConflict)
	case errors.Is(err, agentguard.ErrRetired):
		denyCode(w, err.Error(), "retired", http.StatusConflict)
	case errors.Is(err, agentguard.ErrSponsorCannotApprove):
		denyCode(w, err.Error(), "sponsor_cannot_approve", http.StatusForbidden)
	case errors.Is(err, agentguard.ErrApprovalRequired):
		denyCode(w, err.Error(), "approval_required", http.StatusForbidden)
	default:
		internalError(w, r, "agent kill switch", err)
	}
}
