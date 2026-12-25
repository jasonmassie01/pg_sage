package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agenttools"
)

type agentSampleBackend struct{ *allToolsBackend }

func (agentSampleBackend) TopQueries(context.Context, agenttools.TopQueriesRequest) (
	agenttools.TopQueriesResult, error,
) {
	return agenttools.TopQueriesResult{Queries: []agenttools.TopQuery{
		{QueryID: 9007199254740993, Query: "DO $$ BEGIN PERFORM 'fixture_body'; END $$"},
		{QueryID: 24, Query: "SELECT /* fixture_comment */ 1 WHERE k=4111111111111111",
			Tags: map[string]string{"route": "/orders/:id", "controller": "fixture words here"}},
	}}, nil
}

func TestAGT05TopQueriesBothViews(t *testing.T) {
	s := NewServer(agentSampleBackend{newAllToolsBackend()})
	r := invoke(t, s, operatorContext(context.Background()), toolCall("top_queries", `{}`))
	if r.Error.Code != 0 {
		t.Fatal(r.Error.Message)
	}
	result := objectMap(t, r.Result)
	data := objectMap(t, result["structuredContent"])
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"fixture_body", "fixture_comment", "4111111111111111",
		"fixture words"} {
		if strings.Contains(string(raw), v) {
			t.Errorf("sample in response: %s", v)
		}
	}
	blocks := result["content"].([]any)
	text := objectMap(t, blocks[0])["text"].(string)
	if data["untrusted_note"] != agenttools.UntrustedNote ||
		!strings.HasPrefix(text, `<data label="top_queries">`) ||
		!strings.HasSuffix(text, "</data>") {
		t.Error("missing data label or structured warning")
	}
	for _, v := range []string{"9007199254740993", "DO (text hidden)", "SELECT 1 WHERE k=?",
		"/orders/:id", "(hidden)"} {
		if !strings.Contains(text, v) {
			t.Errorf("missing %s", v)
		}
	}
}
