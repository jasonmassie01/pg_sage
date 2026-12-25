package agenttools

import (
	"encoding/json"
	"strings"
	"testing"
)

// Synthetic sentinels only. A DO block can contain arbitrary text even when
// pg_stat_statements has replaced literals in the adjacent SELECT.
func TestAGT05RealStatementSamples(t *testing.T) {
	f := newFixture(t)
	f.requirePGSS()
	f.resetOwnStatements()
	f.exec(`DO $$ BEGIN PERFORM 'fixture-body-77'; END $$`,
		`SELECT 1 /* fixture-comment-83 */ WHERE 2222222 = 2222222`)
	tools := New(f.pool, Options{})
	for _, by := range []string{"calls", "mean_time", "total_time"} {
		res, err := tools.TopQueries(f.ctx, TopQueriesRequest{Limit: 50, OrderBy: by, IncludePlans: true})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, marker := range []string{"fixture-body-77", "fixture-comment-83", "2222222"} {
			if strings.Contains(text, marker) {
				t.Errorf("%s returned %s", by, marker)
			}
		}
		if !strings.Contains(text, "DO (text hidden)") ||
			!strings.Contains(text, "SELECT $1 WHERE $2 = $3") {
			t.Errorf("%s lost the utility label or normalized statement", by)
		}
	}
}
