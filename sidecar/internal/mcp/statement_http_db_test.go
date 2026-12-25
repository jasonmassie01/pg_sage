package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/agenttools"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// This adapter substitutes just the store for the unit fixture. The runtime,
// transport, scope checks, SQL and result shaping all use product code.
type sampleDBBackend struct {
	*allToolsBackend
	tools *agenttools.Tools
}

func (b sampleDBBackend) TopQueries(ctx context.Context, req agenttools.TopQueriesRequest) (
	agenttools.TopQueriesResult, error,
) {
	return b.tools.TopQueries(ctx, req)
}

func TestAGT05AgentHTTPPostgres(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), testdb.CreateDatabase(t, "agent_samples"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, stmt := range []string{
		"CREATE EXTENSION IF NOT EXISTS pg_stat_statements",
		`DO $$ BEGIN PERFORM 'fixture_body'; END $$`,
		`SELECT /* fixture_comment */ 1 WHERE 777777=777777
             /*route='%2Forders%2F%3Aid',controller='fixture%20words'*/`,
	} {
		if _, err := pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	p, _ := PrincipalFromContext(agentContext(ScopeRead))
	db := sampleDBBackend{newAllToolsBackend(), agenttools.New(pool, agenttools.Options{})}
	url := httpServer(t, NewServer(db), &p).URL
	for _, order := range []string{"total_time", "mean_time", "calls"} {
		args := `{"order_by":"` + order + `","limit":50,"include_plans":false}`
		response, body := post(t, url, toolCall("top_queries", args), nil)
		if response.StatusCode != 200 {
			t.Fatalf("%s HTTP %d", order, response.StatusCode)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "fixture") || strings.Contains(string(raw), "777777") {
			t.Errorf("observed text in %s result", order)
		}
		got := objectMap(t, body["result"])
		text := objectMap(t, got["content"].([]any)[0])["text"].(string)
		text = fencedPayload(t, "top_queries", text)
		data := objectMap(t, got["structuredContent"])
		for _, want := range []string{"DO (text hidden)", "SELECT $1 WHERE $2=$3",
			"/orders/:id", "(hidden)"} {
			if !strings.Contains(text, want) || !strings.Contains(mustJSON(t, data), want) {
				t.Errorf("%s lost %q", order, want)
			}
		}
	}
}
