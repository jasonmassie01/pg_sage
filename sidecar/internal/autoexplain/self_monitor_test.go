package autoexplain

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/selfmonitor"
)

func TestCandidateSQLFiltersSelfMonitoringQueries(t *testing.T) {
	if !strings.Contains(candidateSQL(publicStatements), "current_database()") {
		t.Fatal("candidateSQL must scope pg_stat_statements to current database")
	}
	query := candidateSQL(publicStatements)
	filter := selfmonitor.StatementExclusionSQL("s.query")
	pos, limit := strings.Index(query, filter), strings.LastIndex(query, "LIMIT")
	if filter == "" || pos < 0 || pos >= limit || strings.Contains(query, "NOT ILIKE '%pg_sage%'") {
		t.Fatalf("require tag and schema exclusions before the outer LIMIT: %s", query)
	}
}
