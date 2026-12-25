package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/mcptoken"
)

// MCP API tokens (admin only). A token's secret is shown once, in the
// create response; listings carry only its prefix.

const maxMCPTokenDays = int(mcptoken.MaxLifetime / (24 * time.Hour))

type createMCPTokenBody struct {
	Toolsets      []string `json:"toolsets"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Scopes        []string `json:"scopes"`
	Databases     []string `json:"databases"`
	ExpiresInDays int      `json:"expires_in_days"`
	OwnerUserID   int      `json:"owner_user_id"`
}

// tokenAudit is the audit of a token change the signed-in admin makes;
// the store writes it in the change's own transaction (agentgov-05).
func tokenAudit(r *http.Request) mcptoken.Audit {
	return mcptoken.Audit{ActorUserID: sessionUserID(r), SourceIP: requestClientIP(r)}
}

func registerMCPTokenRoutes(mux *http.ServeMux, pool *pgxpool.Pool) {
	store := mcptoken.NewStore(pool)
	route(mux, "GET /api/v1/mcp/tokens", gateAdmin, listMCPTokensHandler(store))
	route(mux, "POST /api/v1/mcp/tokens", gateAdmin, createMCPTokenHandler(store))
	route(mux, "DELETE /api/v1/mcp/tokens/{id}", gateAdmin, revokeMCPTokenHandler(store))
	route(mux, "PUT /api/v1/mcp/tokens/{id}/toolsets", gateAdmin, updateTokenTools(store))
}

func listMCPTokensHandler(store *mcptoken.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tokens, err := store.List(r.Context())
		if err != nil {
			internalError(w, r, "list mcp tokens", err)
			return
		}
		jsonResponse(w, map[string]any{"tokens": tokens})
	}
}

func createMCPTokenHandler(store *mcptoken.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body createMCPTokenBody
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			deny(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if body.ExpiresInDays < 1 || body.ExpiresInDays > maxMCPTokenDays {
			deny(w, "expires_in_days must be between 1 and 90",
				http.StatusBadRequest)
			return
		}
		if !mintWithinOwnerGrants(w, r, store.Pool(), body) {
			return
		}
		tok, err := store.Create(r.Context(), mcptoken.CreateRequest{
			Toolsets: body.Toolsets, Name: body.Name, Kind: mcptoken.Kind(body.Kind), Scopes: body.Scopes,
			Databases:   body.Databases,
			ExpiresIn:   time.Duration(body.ExpiresInDays) * 24 * time.Hour,
			OwnerUserID: body.OwnerUserID, CreatedBy: authenticatedActor(r),
			Audit: tokenAudit(r),
		})
		if err != nil {
			mcpTokenError(w, r, "create mcp token", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(tok)
	}
}

func revokeMCPTokenHandler(store *mcptoken.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, err := store.Revoke(r.Context(), r.PathValue("id"), authenticatedActor(r),
			tokenAudit(r))
		if err != nil {
			mcpTokenError(w, r, "revoke mcp token", err)
			return
		}
		jsonResponse(w, tok)
	}
}

// mcpTokenError maps store errors: refusals are the caller's to fix (400),
// an unknown token is 404, anything else is logged and hidden.
func mcpTokenError(w http.ResponseWriter, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, mcptoken.ErrNotFound):
		deny(w, "token not found", http.StatusNotFound)
	case errors.Is(err, mcptoken.ErrInvalid), errors.Is(err, mcptoken.ErrApproveForAgent),
		errors.Is(err, mcptoken.ErrOwnerRequired):
		deny(w, strings.TrimPrefix(err.Error(), "mcptoken: "), http.StatusBadRequest)
	case errors.Is(err, mcptoken.ErrPrincipalRequired):
		deny(w, "agent tokens are issued for an agent: POST /api/v1/agents/{id}/tokens",
			http.StatusBadRequest)
	default:
		internalError(w, r, op, err)
	}
}

func updateTokenTools(store *mcptoken.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Toolsets []string `json:"toolsets"`
		}
		if !decodeStrict(w, r, &body) {
			return
		}
		tok, err := store.SetToolsets(r.Context(), r.PathValue("id"), body.Toolsets, tokenAudit(r))
		if err != nil {
			mcpTokenError(w, r, "update mcp toolsets", err)
			return
		}
		jsonResponse(w, tok)
	}
}
