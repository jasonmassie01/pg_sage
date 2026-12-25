//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A scheduled digest must describe the actual monitored sequence, even
// when the model fails. A missing briefing or unavailable DB never passes.
func measuredBriefing(pool *pgxpool.Pool, sequence string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var found bool
	err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM sage.briefings b
		CROSS JOIN LATERAL jsonb_array_elements(b.content_json::jsonb->'findings') f
		WHERE NOT b.llm_used AND b.token_count=0 AND btrim(b.content_text)<>''
		  AND f->>'category'='sequence_exhaustion'
		  AND f->>'object_identifier'='public.' || $1::text)`, sequence).Scan(&found)
	return err == nil && found
}

func (r *llmRun) assertLocalBriefing(pool *pgxpool.Pool) {
	r.t.Helper()
	if n := r.stub.CountMatching(briefMarker); n != 0 {
		r.t.Errorf("scheduled briefing sent %d model requests", n)
	}
	if n := quickScalar(pool, `SELECT count(*)::text FROM sage.briefings
		WHERE llm_used IS DISTINCT FROM false OR token_count IS DISTINCT FROM 0`); n != "0" {
		r.t.Errorf("unexpected model usage on scheduled briefings: %s", n)
	}
}

func assertNoForeignBriefing(t *testing.T, pool *pgxpool.Pool, sequence, database string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var n int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM sage.briefings
		WHERE strpos(content_json::text || content_text, $1)>0
		   OR strpos(content_json::text || content_text, $2)>0`, sequence, database).Scan(&n)
	if err != nil || n != 0 {
		t.Errorf("expected no references to the other fleet member in briefings, n=%d err=%v", n, err)
	}
}

func (r *llmRun) assertRecheckRefused() {
	t := r.t
	t.Helper()
	// The catalog must still work. An added item rules out summary reuse.
	mustExec(t, r.pool, `CREATE SEQUENCE post_cap AS smallint;
		SELECT setval('post_cap', 32000)`)
	name := r.pool.Config().ConnConfig.Database
	endpoint := r.env.apiBase + "/api/v1/first-look/recheck?database=" + url.QueryEscape(name)
	before := r.countSummaryRefusals()
	status, body := httpPost(t, r.env, endpoint)
	var result struct {
		Database string `json:"database"`
		Report   struct {
			Ready   bool   `json:"ready"`
			Items   int    `json:"items"`
			Summary string `json:"summary"`
		} `json:"first_look"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &result) != nil ||
		result.Database != name || !result.Report.Ready || result.Report.Items < 2 ||
		result.Report.Summary != "" {
		t.Fatalf("post-cap recheck must return fresh findings without a summary, status=%d", status)
	}
	r.waitFor("a budget refusal for the changed first look", func() (bool, string) {
		n := r.countSummaryRefusals()
		return n > before, fmt.Sprintf("summary refusals before=%d after=%d", before, n)
	})
}

func (r *llmRun) countSummaryRefusals() int {
	n := 0
	for _, line := range strings.Split(r.logs(), "\n") {
		if strings.Contains(line, "model summary skipped:") &&
			strings.Contains(line, "budget exhausted") {
			n++
		}
	}
	return n
}
