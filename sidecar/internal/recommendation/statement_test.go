package recommendation

import "testing"

// This compares local SQL before exact revision binding. It is a pure
// comparator, with no database reads or shared state.
func TestSameStatement(t *testing.T) {
	const sql = `CREATE INDEX CONCURRENTLY "Idx" ON "Sales"."Order" (id) WHERE flag='A  B'`
	for _, pair := range []struct {
		a, b string
		want bool
	}{
		{sql, sql + " ; ", true},
		{sql, "create   INDEX concurrently \"Idx\" ON \"Sales\".\"Order\" (id) WHERE flag='A  B'", true},
		{sql, sql + "; SELECT 1", false},
		{`SELECT "Order"`, `SELECT "order"`, false},
		{`SELECT 'A  B'`, `SELECT 'A B'`, false},
		{`SELECT 'A''B'`, `SELECT 'A''b'`, false},
		{"DROP INDEX i", "DROP INDEX CONCURRENTLY i", false},
		{"", "", false}, {"   ", ";", false}, {"ANALYZE a --x", "analyze a --X", false},
		{"SELECT $x$UPPER$x$", "SELECT $x$upper$x$", false},
		{"SELECT 'open", "SELECT 'open", false},
	} {
		if got := SameStatement(pair.a, pair.b); got != pair.want {
			t.Errorf("%q vs %q: %v", pair.a, pair.b, got)
		}
	}
}
