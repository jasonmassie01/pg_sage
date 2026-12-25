package permission

import "testing"

// StatementFacts is stateless. A claim of safe size or session state is not
// derivable from SQL. Real admission remains in the executor contract.
func TestFactsComeFromOperationNotQuotedContent(t *testing.T) {
	for _, tc := range []struct {
		kind, sql string
		want      Facts
	}{
		{"create_index_concurrently", `CREATE INDEX CONCURRENTLY "unique" ON x(a)`,
			Facts{NotUnique: true, Concurrently: true}},
		{"create_index_concurrently", "create UNIQUE index concurrently a on t(id)",
			Facts{Concurrently: true}},
		{"create_index_concurrently", "create index i on t(concurrently)", Facts{NotUnique: true}},
		{"create_index_concurrently", "", Facts{}},
		{"create_index_concurrently", "-- CREATE INDEX CONCURRENTLY i ON t(id)", Facts{}},
		{"set_table_autovacuum", "ALTER TABLE t SET (autovacuum_vacuum_threshold=50)",
			Facts{KeepsCleanup: true}},
		{"set_table_autovacuum", "ALTER TABLE t SET (toast.autovacuum_enabled=false)", Facts{}},
		{"set_table_autovacuum", "ALTER TABLE t RESET (autovacuum_enabled)", Facts{}},
		{"set_table_autovacuum", "ALTER TABLE t SET (autovacuum_enabled=true)", Facts{}},
		{"terminate_backend", "SELECT pg_terminate_backend(1)", Facts{}},
	} {
		if got := StatementFacts(tc.kind, tc.sql); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.sql, got, tc.want)
		}
	}
}
