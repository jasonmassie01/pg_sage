package tuner

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/selfmonitor"
)

func TestFilterSelfMonitoringCandidates(t *testing.T) {
	candidates := []candidate{
		{
			QueryID: 1,
			Query:   "SELECT data FROM sage.snapshots WHERE category = $1",
			Calls:   100,
		},
		{
			QueryID: 2,
			Query:   "SELECT * FROM public.orders WHERE id = $1",
			Calls:   100,
		},
	}

	got := filterSelfMonitoringCandidates(candidates)
	if len(got) != 1 {
		t.Fatalf("candidates = %d, want 1", len(got))
	}
	if got[0].QueryID != 2 {
		t.Fatalf("queryid = %d, want 2", got[0].QueryID)
	}
}

func TestCandidateSQLFiltersSelfMonitoringQueriesBeforeLimit(t *testing.T) {
	if !strings.Contains(qualifiedCandidateSQL, "current_database()") {
		t.Fatal("candidateSQL must scope candidates to current database")
	}
	query := qualifiedCandidateSQL
	filter := selfmonitor.StatementExclusionSQL("query")
	pos, limit := strings.Index(query, filter), strings.LastIndex(query, "LIMIT")
	if filter == "" || pos < 0 || pos >= limit || strings.Contains(query, "NOT ILIKE '%pg_sage%'") {
		t.Fatalf("require tag and schema exclusions before the outer LIMIT: %s", query)
	}
}

// qualifiedCandidateSQL is candidateSQL over a qualified view
// (security-01c-q made the statement a builder).
var qualifiedCandidateSQL = candidateSQL(`"ext"."pg_stat_statements"`)
