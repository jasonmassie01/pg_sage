package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

type connectionAccess struct {
	Enabled   bool   `json:"enabled"`
	Transport string `json:"transport"`
	Available bool   `json:"available"`
	mgr       *fleet.DatabaseManager
}

func connectionFor(cfg *config.Config, mgr *fleet.DatabaseManager, live bool) connectionAccess {
	if cfg == nil {
		return connectionAccess{}
	}
	return connectionAccess{Enabled: cfg.MCP.Enabled, Transport: cfg.MCP.Transport,
		Available: live && mgr != nil && cfg.MCP.Enabled && cfg.MCP.Transport == "http", mgr: mgr}
}

type connectAgentBody struct {
	Name       string          `json:"name"`
	Tool       string          `json:"tool"`
	Databases  []string        `json:"databases"`
	Toolsets   []string        `json:"toolsets"`
	Production map[string]bool `json:"production"`
}

// The operator may narrow this agent to nonproduction. A checkbox in an
// agent form cannot weaken the environment binding of a shared database.
func connectEnvironment(b connectAgentBody, known func(string) bool) (agentguard.Env, error) {
	switch b.Tool {
	case "claude-code", "cursor", "other":
	default:
		return "", errors.New("choose a supported tool")
	}
	if !agentguard.ValidName(b.Name) {
		return "", errors.New("choose a name with 2–63 lowercase letters, digits or dashes")
	}
	if len(b.Databases) == 0 || len(b.Databases) > 100 {
		return "", errors.New("choose between 1 and 100 databases")
	}
	seen := map[string]bool{}
	env := agentguard.EnvStage
	for _, n := range b.Databases {
		if n == "" || n == "*" || n == "all" || seen[n] || validateDatabaseParam(n) != nil || !known(n) {
			return "", errors.New("choose registered databases only, once each")
		}
		seen[n] = true
		if prod, ok := b.Production[n]; !ok || prod {
			env = agentguard.EnvProd
		}
	}
	for n := range b.Production {
		if !seen[n] {
			return "", errors.New("production choices must match the selected databases")
		}
	}
	return env, nil
}

func (a *agentRoutes) connect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !recoveryAdmin(r) {
		deny(w, "Sign in as an administrator.", 403)
		return
	}
	if !a.connection.Available {
		deny(w, "Agent access over HTTP is unavailable.", 409)
		return
	}
	var body connectAgentBody
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32768))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		dec.Decode(&body) != nil || !errors.Is(dec.Decode(new(struct{})), io.EOF) {
		deny(w, "Check the name, tool and database choices.", 400)
		return
	}
	env, err := connectEnvironment(body, func(n string) bool {
		return a.connection.mgr.GetInstance(n) != nil
	})
	if err != nil {
		deny(w, err.Error(), 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	p, tok, err := a.store.Connect(ctx, agentguard.ConnectRequest{Name: body.Name,
		CreatedBy: authenticatedActor(r), Databases: body.Databases, StageOnly: env == agentguard.EnvStage,
		Toolsets: body.Toolsets, Audit: governanceAudit(r, "")})
	if errors.Is(err, agentguard.ErrDuplicateName) {
		deny(w, "There is already an agent with this name.", 409)
		return
	}
	if err != nil {
		agentError(w, r, "connect agent", err)
		return
	}
	writeJSONStatus(w, 201, map[string]any{"agent": p, "token": tok})
}

// A validated key proves contact, not a successful query. Never return a
// secret, token list, SQL or row data to the status poll.
func (a *agentRoutes) connectionStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	p, err := a.store.Get(ctx, r.PathValue("id"))
	if err != nil {
		agentError(w, r, "read agent", err)
		return
	}
	var last *time.Time
	err = a.pool.QueryRow(ctx, `/* pg_sage */ SELECT max(last_used_at)
 FROM sage.mcp_tokens WHERE principal_id=$1 AND revoked_at IS NULL AND expires_at>now()`,
		p.ID).Scan(&last)
	if err != nil {
		internalError(w, r, "read agent key use", err)
		return
	}
	jsonResponse(w, map[string]any{"id": p.ID, "status": p.Status, "last_call_at": last})
}
