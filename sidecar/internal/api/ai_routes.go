package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/databricksauth"
	"github.com/pg-sage/sidecar/internal/egress"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/store"
)

type aiProvider struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	Editable bool   `json:"endpoint_editable"`
	Key      string `json:"key"`
}

var aiProviders = []aiProvider{
	{"openai", "OpenAI", "https://api.openai.com/v1", false, "needed"},
	{"gemini", "Google Gemini", "https://generativelanguage.googleapis.com/v1beta/openai",
		false, "needed"},
	{"anthropic", "Anthropic", "https://api.anthropic.com/v1", false, "needed"},
	{"ollama", "Ollama", "http://localhost:11434/v1", true, "none"},
	{"local", "Local server", "", true, "optional"},
	{"databricks", "Databricks", "", true, "none"},
	{"other", "Other compatible service", "", true, "needed"},
}

type aiRequest struct {
	Provider string  `json:"provider"`
	Endpoint string  `json:"endpoint"`
	Key      string  `json:"api_key"`
	Model    string  `json:"model"`
	Daily    *int    `json:"daily_tokens"`
	Expected *uint64 `json:"expected_generation"`
}

func decodeAI(raw []byte, pin bool) (aiRequest, bool) {
	var req aiRequest
	var keys map[string]json.RawMessage
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		d.Decode(&req) != nil || json.Unmarshal(raw, &keys) != nil || keys == nil || pin && req.Expected == nil {
		return req, false
	}
	for k, v := range keys {
		if string(v) == "null" || strings.ToLower(k) != k {
			return req, false
		}
	}
	return req, true
}

func (r aiRequest) candidate(c config.LLMConfig) (config.LLMConfig, string) {
	c.APIKey = ""
	var p aiProvider
	for _, v := range aiProviders {
		if r.Provider == v.ID {
			p = v
			break
		}
	}
	if p.ID == "" {
		return c, "provider_unknown"
	}
	addr, problem := r.address(p, c)
	if problem != "" {
		return c, problem
	}
	c.Auth = "api_key"
	if p.ID == "databricks" {
		c.Auth = "databricks"
	}
	c.Endpoint, c.Model, c.Enabled = addr, strings.TrimSpace(r.Model), true
	if p.Key != "none" {
		c.APIKey = strings.TrimSpace(r.Key)
	}
	if isMaskedSecretUpdate("llm.api_key", c.APIKey) {
		return c, "key_missing"
	}
	if r.Daily != nil {
		if config.CheckDailyTokens(*r.Daily) != nil {
			return c, "invalid_limit"
		}
		c.DailyTokens, c.UseDailyTokens = *r.Daily, true
	}
	if c.Model == "" {
		return c, "model_missing"
	}
	if !c.Ready() {
		return c, "key_missing"
	}
	return c, ""
}

func (r aiRequest) address(p aiProvider, c config.LLMConfig) (string, string) {
	addr := strings.TrimRight(strings.TrimSpace(r.Endpoint), "/")
	if addr == "" {
		addr = p.Endpoint
	}
	if !p.Editable && addr != p.Endpoint {
		return "", "address_blocked"
	}
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || egress.CheckURL(u) != nil {
		return "", "address_blocked"
	}
	if p.ID == "local" || p.ID == "ollama" {
		if !config.LocalModelEndpoint(addr) {
			return "", "address_blocked"
		}
	}
	if u.Scheme == "http" && !config.LocalModelEndpoint(addr) {
		return "", "address_plain_http"
	}
	if p.ID == "databricks" && c.Auth == "databricks" && c.Endpoint != "" &&
		!sameLLMOrigin(addr, c.Endpoint) {
		return "", "address_blocked"
	}
	return addr, ""
}

type aiRoutes struct {
	controller *config.ConfigController
	store      *store.ConfigStore
	mu         sync.Mutex
	generation uint64
	connection *llm.Connection
}

func registerAIRoutes(mux *http.ServeMux, cs *store.ConfigStore, ctrl *config.ConfigController) {
	a := &aiRoutes{controller: ctrl, store: cs}
	route(mux, "GET /api/v1/ai/providers", gateAdmin, http.HandlerFunc(a.read))
	route(mux, "POST /api/v1/ai/models", gateAdmin, http.HandlerFunc(a.edit))
	route(mux, "POST /api/v1/ai/connect", gateAdmin, http.HandlerFunc(a.edit))
	route(mux, "POST /api/v1/ai/disconnect", gateAdmin, http.HandlerFunc(a.edit))
	route(mux, "POST /api/v1/ai/test", gateAdmin, http.HandlerFunc(a.edit))
	route(mux, "GET /api/v1/ai/status", gateViewer, http.HandlerFunc(a.read))
	route(mux, "GET /api/v1/ai/sent", gateAdmin, http.HandlerFunc(a.read))
	route(mux, "GET /api/v1/ai/example", gateAdmin, http.HandlerFunc(a.read))
}

func (a *aiRoutes) read(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch strings.TrimPrefix(r.URL.Path, "/api/v1/ai/") {
	case "providers":
		jsonResponse(w, map[string]any{"providers": aiProviders})
	case "sent":
		if !recoveryAdmin(r) {
			deny(w, "Administrator sign-in required.", 403)
			return
		}
		if a.store.AuditAIHistory(r.Context(), UserFromContext(r.Context()).ID) != nil {
			deny(w, "Could not record access to the AI activity log.", 503)
			return
		}
		jsonResponse(w, llm.Sent())
	case "example":
		jsonResponse(w, map[string]string{"example": "Example only. A query fingerprint, " +
			"its timing, table and index definitions may be sent for index advice. " +
			"Questions include the words you type and the evidence used to answer."})
	default:
		a.status(w, r)
	}
}

func (a *aiRoutes) editable(cfg *config.Config) bool {
	if a.store == nil || cfg == nil {
		return false
	}
	for _, path := range []string{"llm.enabled", "llm.model", "llm.auth", "llm.api_key", "llm.endpoint"} {
		if cfg.IsExplicit(path) {
			return false
		}
	}
	return true
}

func (a *aiRoutes) status(w http.ResponseWriter, r *http.Request) {
	if a.controller == nil {
		deny(w, "AI settings unavailable.", 503)
		return
	}
	s := a.controller.Active()
	if s.Config == nil {
		deny(w, "AI settings unavailable.", 503)
		return
	}
	c := s.Config.LLM
	state := "not_connected"
	if c.Ready() {
		state = "configured"
	}
	data := map[string]any{"generation": s.Generation, "model": c.Model,
		"can_edit": a.editable(s.Config) && recoveryAdmin(r), "daily_tokens": c.DailyTokens,
		"shared_limit": c.UseDailyTokens, "limit_locked": s.Config.IsExplicit("llm.daily_tokens")}
	if c.Model == "" && c.Enabled {
		data["last_problem"] = map[string]string{"code": "model_missing"}
	}
	a.mu.Lock()
	if check := a.connection; check != nil && a.generation == s.Generation && c.Ready() {
		state = "connected"
		data["can_tools"] = check.CanTools
		data["missing"] = check.Missing
		if check.Code != "" {
			state = "needs_setup"
			data["last_problem"] = map[string]string{"code": check.Code}
		}
	}
	a.mu.Unlock()
	data["state"] = state
	addAIUsage(r, data)
	jsonResponse(w, data)
}

func (a *aiRoutes) edit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !recoveryAdmin(r) {
		deny(w, "Administrator sign-in required.", 403)
		return
	}
	if a.controller == nil {
		deny(w, "AI settings unavailable.", 503)
		return
	}
	op := strings.TrimPrefix(r.URL.Path, "/api/v1/ai/")
	writing := op == "connect" || op == "disconnect"
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if op == "test" && len(raw) == 0 {
		raw = []byte("{}")
	}
	req, ok := decodeAI(raw, writing)
	if err != nil || !ok {
		deny(w, "Check the connection form and refresh.", 400)
		return
	}
	s := a.controller.Desired()
	if s.Config == nil {
		deny(w, "No active configuration.", 503)
		return
	}
	if op == "connect" && req.Key != "" && !a.store.CanSaveAIKey() {
		denyCode(w, "Set up encrypted storage before saving an API key.", "key_storage", 409)
		return
	}
	if writing {
		if !a.editable(s.Config) || req.Daily != nil && s.Config.IsExplicit("llm.daily_tokens") {
			denyCode(w, "AI settings are managed in the configuration file.", "set_in_file", 409)
			return
		}
		if *req.Expected != s.Generation {
			denyCode(w, "AI settings changed. Refresh and review them.", "content_changed", 409)
			return
		}
	}
	if op == "disconnect" {
		a.save(w, r, req, s.Config.LLM, nil)
		return
	}
	a.probe(w, r, op, req, s)
}

func (a *aiRoutes) probe(w http.ResponseWriter, r *http.Request, op string,
	req aiRequest, s config.ConfigSnapshot) {
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	c := s.Config.LLM
	if op != "test" {
		if op == "models" && req.Model == "" {
			req.Model = "discovery"
		}
		var code string
		c, code = req.candidate(c)
		if code != "" {
			aiProblem(w, code)
			return
		}
	} else if !c.Ready() {
		aiProblem(w, "not_configured")
		return
	}
	client, code := aiTransport(ctx, c)
	if code != "" {
		aiProblem(w, code)
		return
	}
	if op == "models" {
		models, err := modelsForConfig(ctx, c, client, databricksauth.ListModelServices)
		if err != nil {
			aiProblem(w, "list_unavailable")
			return
		}
		jsonResponse(w, map[string]any{"models": models})
		return
	}
	check := llm.Check(ctx, c, client)
	if op == "test" {
		a.record(s.Generation, &check)
	}
	if check.Code != "" {
		aiProblem(w, check.Code)
		return
	}
	if op == "test" {
		jsonResponse(w, check)
		return
	}
	a.save(w, r, req, c, &check)
}

func aiTransport(ctx context.Context, c config.LLMConfig) (*http.Client, string) {
	if config.LocalModelEndpoint(c.Endpoint) || c.Auth == "databricks" {
		client := egress.HTTPClient(0)
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return client, ""
	}
	if validateLLMDiscoveryEndpoint(ctx, c.Endpoint) != nil {
		return nil, "address_blocked"
	}
	return safeLLMDiscoveryHTTPClient(), ""
}

func (a *aiRoutes) record(gen uint64, c *llm.Connection) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if gen >= a.generation {
		a.connection, a.generation = c, gen
	}
}

func (a *aiRoutes) save(w http.ResponseWriter, r *http.Request, req aiRequest,
	c config.LLMConfig, check *llm.Connection) {
	body := map[string]any{"expected_generation": float64(*req.Expected),
		"llm.enabled": false, "llm.api_key": ""}
	if check != nil {
		body["llm.enabled"], body["llm.api_key"], body["llm.endpoint"] = true, c.APIKey, c.Endpoint
		body["llm.model"], body["llm.auth"] = c.Model, c.Auth
		if req.Daily != nil {
			body["llm.daily_tokens"] = *req.Daily
		}
	}
	user := UserFromContext(r.Context())
	controlledGlobalConfig(w, r, a.store, a.controller, body, user.ID, func(result config.ApplyResult) {
		a.record(result.DesiredGeneration, check)
		reply := map[string]any{"state": "not_connected", "generation": result.DesiredGeneration}
		if check != nil {
			reply["state"], reply["model"] = "connected", c.Model
			reply["can_tools"], reply["missing"] = check.CanTools, check.Missing
			reply["tokens"], reply["latency_ms"] = check.Tokens, check.Latency
			reply["can_chat"] = true
			if result.ActiveGeneration != result.DesiredGeneration {
				reply["state"] = "pending_restart"
			}
		}
		jsonResponse(w, reply)
	})
}

func aiProblem(w http.ResponseWriter, code string) {
	message := map[string]string{
		"provider_unknown":        "Choose an AI service.",
		"address_plain_http":      "Use HTTPS for a hosted service.",
		"address_blocked":         "Check the service address and connection settings.",
		"key_missing":             "Enter a new key for this service.",
		"model_missing":           "Enter a model name.",
		"invalid_limit":           "Use 0 for unlimited or 50,000 to 50,000,000 tokens.",
		"key_refused":             "The service refused the key. Check the key and its model access.",
		"not_reachable":           "The AI service did not answer. Check its address and that it is running.",
		"not_reachable_container": "The service is unreachable from the pg_sage container.",
		"not_configured":          "Connect an AI service before testing.",
		"rate":                    "The service is busy. Wait before testing again.",
		"timeout":                 "The AI service took too long to answer.",
		"request_refused":         "The service refused the request. Check the model name and tool support.",
		"list_unavailable":        "Could not list models. Enter a name manually.",
	}[code]
	if message == "" {
		message = "Could not confirm the connection. Check the model and try again."
	}
	denyCode(w, message, code, 422)
}
