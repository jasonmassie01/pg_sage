package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentguard"
)

type AgentRoleInput struct {
	Principal string `json:"-"`
	Reviewer  int    `json:"-"`
	Database  string `json:"database"`
	Decision  string `json:"decision"`
	Revision  string `json:"revision,omitempty"`
}

type AgentRoleReply struct {
	Principal string   `json:"principal_id"`
	Database  string   `json:"database"`
	Target    string   `json:"target"`
	Revision  string   `json:"revision"`
	Ready     bool     `json:"ready"`
	Problems  []string `json:"problems,omitempty"`
	Action    string   `json:"action_id,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

type AgentRoleService func(context.Context, AgentRoleInput) (AgentRoleReply, error)

var ErrRoleChanged = errors.New("agent or database changed since login review")

func registerRoleSetup(mux *http.ServeMux, svc AgentRoleService) {
	route(mux, "POST /api/v1/agents/{id}/role", gateAdmin, roleHandler(svc))
}

func roleHandler(svc AgentRoleService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		req := AgentRoleInput{Principal: r.PathValue("id"), Reviewer: sessionUserID(r)}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF ||
			!agentguard.ValidID(req.Principal) || strings.TrimSpace(req.Database) == "" ||
			req.Database == "all" || !validRoleChoice(req) {
			unprocessable(w, "Choose one agent and database. Review the login before applying.")
			return
		}
		if req.Reviewer <= 0 {
			writeGrantError(w, r, agentguard.ErrApprovalRequired)
			return
		}
		if svc == nil {
			writeGrantError(w, r, agentguard.ErrUnavailable)
			return
		}
		res, err := svc(r.Context(), req)
		if errors.Is(err, ErrRoleChanged) {
			blockedBody(w, "agent_role_changed", err.Error(), "Check the login again.")
			return
		}
		writeGrantResult(w, r, res, err, http.StatusOK)
	}
}

func validRoleChoice(r AgentRoleInput) bool {
	return (r.Decision == "review" && r.Revision == "") ||
		(r.Decision == "apply" && len(r.Revision) == 64)
}
