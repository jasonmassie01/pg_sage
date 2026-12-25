//go:build cgo

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

const scheduledHistorySQL = "SELECT hours_ago, calls, mean_ms FROM review_hourly " +
	"ORDER BY calls DESC LIMIT 2"

// Exercise the production parser and model protocol. The model must receive the
// bounded read on its next turn, not just a fabricated audit receipt.
func TestScheduledDiscoveryUsesParsedHistory(t *testing.T) {
	rt := boundaryRuntime(t, "parsed_history")
	steadyHours(t, rt)
	hits := attachSQLProvider(t, rt)
	v := scheduleBoundary(t, rt, 18)
	requireDiscovery(t, rt, v)
	s := requireReviewStage(t, v, "history_1", "done")
	parsed, err := sqlast.InspectBrokeredRead(scheduledHistorySQL)
	if err != nil || parsed.Fingerprint == "" {
		t.Fatalf("parse expected statement: %v", err)
	}
	var receipt struct {
		Profile     string `json:"profile"`
		View        string `json:"view"`
		SQL         string `json:"sql"`
		Requested   int    `json:"requested_hours"`
		Observed    int    `json:"observed_hours"`
		Fingerprint string `json:"fingerprint"`
		InputSHA    string `json:"input_sha256"`
		Rows        []struct {
			Hour  int     `json:"hours_ago"`
			Calls int     `json:"calls"`
			Mean  float64 `json:"mean_ms"`
		} `json:"rows"`
	}
	err = json.Unmarshal(s.Output, &receipt)
	if err != nil || hits.Load() != 2 || receipt.Profile != "review_telemetry_v1" ||
		receipt.View != "review_hourly" || receipt.Requested != 2 || receipt.Observed != 2 ||
		receipt.Fingerprint != parsed.Fingerprint || receipt.SQL != parsed.Canonical ||
		len(receipt.InputSHA) != 64 ||
		len(receipt.Rows) != 2 || receipt.Rows[0].Hour != 1 || receipt.Rows[1].Hour != 2 ||
		receipt.Rows[0].Calls != 40 || receipt.Rows[1].Calls != 20 ||
		receipt.Rows[0].Mean != 2 || receipt.Rows[1].Mean != 2 {
		t.Fatalf("unexpected parsed history receipt: %+v hits=%d err=%v", receipt, hits.Load(), err)
	}
}

func attachSQLProvider(t *testing.T, rt *databaseRuntime) *atomic.Int32 {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turn := hits.Add(1)
		name, args := "read_review_history", `{"hours":2,"sql":"`+scheduledHistorySQL+`"}`
		if turn == 2 {
			expectSQLResult(t, r)
			name, args = "submit_review", `{"ranking":[],"hypotheses":[],"report":[]}`
		}
		fn := map[string]string{"name": name, "arguments": args}
		call := map[string]any{"id": name, "type": "function", "function": fn}
		msg := map[string]any{"role": "assistant", "tool_calls": []any{call}}
		choice := map[string]any{"message": msg, "finish_reason": "tool_calls"}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{choice}, "usage": map[string]int{
				"prompt_tokens": 90, "completion_tokens": 20, "total_tokens": 110},
		}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := config.LLMConfig{Enabled: true, Endpoint: srv.URL, Model: "local-review",
		APIKey: randomSuffix(t), TimeoutSeconds: 30, TokenBudgetDaily: 100000}
	rt.llmManager = llm.NewManager(nil, nil, false).WithReview(llm.New(&cfg,
		func(string, string, ...any) {}))
	return &hits
}

func expectSQLResult(t *testing.T, r *http.Request) {
	t.Helper()
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		t.Error(err)
		return
	}
	for _, m := range req.Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "hours_ago") &&
			strings.Contains(m.Content, "mean_ms") && strings.Contains(m.Content, "fingerprint") {
			checkHistoryRowsOnWire(t, m.Content)
			return
		}
	}
	t.Error("second provider turn lacks telemetry columns or query fingerprint")
}

func checkHistoryRowsOnWire(t *testing.T, content string) {
	t.Helper()
	_, text, start := strings.Cut(content, "\n{")
	raw, end := strings.CutSuffix(text, "\n</data>")
	// The model-tier evidence pack may have already assigned earlier aliases.
	alias, _, _ := strings.Cut(content, " ")
	n, aliasErr := strconv.Atoi(strings.TrimPrefix(alias, "E"))
	label := `<data label="result` + alias + `">`
	if !start || !end || aliasErr != nil || n <= 0 || !strings.HasPrefix(alias, "E") ||
		!strings.Contains(content, "(citable as "+alias+")\n"+label+"\n{") {
		t.Error("model turn lacks delimited history evidence")
		return
	}
	var got struct {
		Fingerprint string `json:"fingerprint"`
		Rows        []struct {
			Hour  int     `json:"hours_ago"`
			Calls int     `json:"calls"`
			Mean  float64 `json:"mean_ms"`
		} `json:"rows"`
	}
	parsed, parseErr := sqlast.InspectBrokeredRead(scheduledHistorySQL)
	if err := json.Unmarshal([]byte("{"+raw), &got); err != nil || parseErr != nil ||
		got.Fingerprint != parsed.Fingerprint || len(got.Rows) != 2 ||
		got.Rows[0].Hour != 1 || got.Rows[0].Calls != 40 || got.Rows[0].Mean != 2 ||
		got.Rows[1].Hour != 2 || got.Rows[1].Calls != 20 || got.Rows[1].Mean != 2 {
		t.Errorf("ordered measurements or query identity missing on wire: %v %v", parseErr, err)
	}
}
