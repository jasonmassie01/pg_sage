package llm

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

type Connection struct {
	CanTools bool     `json:"can_tools"`
	Code     string   `json:"code,omitempty"`
	Missing  []string `json:"missing"`
	Tokens   int      `json:"tokens"`
	Latency  int64    `json:"latency_ms"`
}

// Check never sends database content. Only the name of a zero-argument
// confirmation function is requested and no provider instruction is executed.
//
//llm:no-db-content constant setup prompt with an empty tool schema.
func Check(ctx context.Context, cfg config.LLMConfig, httpClient *http.Client) Connection {
	var out Connection
	if !cfg.Ready() {
		out.Code = "not_configured"
		return out
	}
	c := New(&cfg, func(_, _ string, _ ...any) {})
	if httpClient != nil {
		c.httpClient = httpClient
	}
	ctx, cancel := context.WithTimeout(WithPurpose(ctx, "probe"), 15*time.Second)
	defer cancel()
	start := time.Now()
	msgs := []Message{{Role: "user", Content: "Call confirm with no arguments to verify tool support."}}
	tools := []ToolSpec{{Name: "confirm", Description: "Confirm that tools work.",
		Parameters: []byte(`{"type":"object","properties":{},"additionalProperties":false}`)}}
	r, err := c.ChatWithTools(ctx, msgs, tools, ToolOptions{MaxTokens: 128})
	out.Latency = time.Since(start).Milliseconds()
	out.Tokens = r.Tokens
	if err != nil {
		out.Code = connectCode(probeClass(err), cfg)
		return out
	}
	out.CanTools = len(r.ToolCalls) == 1 && r.ToolCalls[0].Name == "confirm"
	if !out.CanTools {
		if r.Content == "" {
			out.Code = "no_answer"
		}
		out.Missing = []string{"ask", "index_ideas", "settings_ideas", "incident_notes"}
	}
	return out
}

func connectCode(class string, cfg config.LLMConfig) string {
	switch class {
	case "auth":
		return "key_refused"
	case "rate":
		return "rate"
	case "timeout":
		return "timeout"
	case "caller":
		return "request_refused"
	case "budget":
		return "budget"
	case "transport":
		if os.Getenv("SAGE_IN_CONTAINER") == "1" && config.LocalModelEndpoint(cfg.Endpoint) {
			return "not_reachable_container"
		}
		return "not_reachable"
	default:
		return "no_answer"
	}
}
