package api

import (
	"context"
	"net/http"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/llm"
)

type aiUsageKey struct{}

func withAIUsage(b LLMBudgetRegistry, h http.Handler) http.Handler {
	if b == nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/ai/status", "/api/v1/home", "/api/v1/databases":
			r = r.WithContext(context.WithValue(r.Context(), aiUsageKey{}, b))
		}
		h.ServeHTTP(w, r)
	})
}

func homeForRequest(r *http.Request, rows []fleet.DatabaseStatus, scope string) homeSnapshot {
	h := homeOverview(rows, scope)
	if clients, ok := r.Context().Value(aiUsageKey{}).(LLMBudgetRegistry); ok {
		h.AIProblem = aiHealth(clients.TokenStatus())
	}
	return h
}

func aiHealth(rows map[string]llm.ClientStatus) *llm.AIProblem {
	var last time.Time
	var issue *llm.AIProblem
	for _, c := range rows {
		if !c.Enabled || c.LastSuccessAt == nil || !c.CircuitOpen || c.LastErrorAt == nil ||
			!c.LastErrorAt.After(*c.LastSuccessAt) || !c.LastErrorAt.After(last) {
			continue
		}
		last = *c.LastErrorAt
		issue = llm.QuestionProblem(c.LastErrorClass, 0)
	}
	return issue
}

// Never include registry keys here. They may name a database outside the viewer's scope.
func addAIUsage(r *http.Request, data map[string]any) {
	b, ok := r.Context().Value(aiUsageKey{}).(LLMBudgetRegistry)
	if !ok {
		return
	}
	if global, ok := b.(LLMGlobalBudgetReporter); ok {
		today := global.GlobalBudget()
		data["today"] = map[string]any{"limit": today.Ceiling, "used": today.Used,
			"reserved": today.Reserved, "exhausted": today.Exhausted}
	}
	clients := b.TokenStatus()
	if p := aiHealth(clients); p != nil {
		data["last_problem"] = p
		data["state"] = "interrupted"
	}
	var latest time.Time
	for _, c := range clients {
		if c.Enabled && c.LastSuccessAt != nil && c.LastSuccessAt.After(latest) {
			latest = *c.LastSuccessAt
		}
	}
	if !latest.IsZero() {
		data["last_success_at"] = latest
		if data["state"] == "configured" {
			data["state"] = "connected"
		}
	}
}
