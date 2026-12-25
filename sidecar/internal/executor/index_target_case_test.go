package executor

import (
	"errors"
	"slices"
	"testing"
)

// Pure binding tests. Live CREATE INDEX and rollback are covered by the
// verified-index integration suite.
func TestManualTargetFoldsOnlyBareNames(t *testing.T) {
	for _, tc := range []struct {
		sql, schema, table string
		cols               []string
	}{
		{"CREATE INDEX CONCURRENTLY i ON Orders(Status)", "", "orders", []string{"status"}},
		{`CREATE INDEX i ON Sales."Orders" ("Status", Ref DESC)`, "sales", "Orders",
			[]string{"Status", "ref"}},
		{`CREATE INDEX "on this" ON "Sales"."Order  Items" ("Line Item", "A""B")`,
			"Sales", "Order  Items", []string{"Line Item", `A"B`}},
	} {
		s, r, c, ok := parseCreateIndexTarget(tc.sql)
		if !ok || s != tc.schema || r != tc.table || !slices.Equal(c, tc.cols) {
			t.Errorf("%q -> %s %s %v", tc.sql, s, r, c)
		}
	}
	s, n, ok := createIndexName("CREATE INDEX ON Orders(Status)")
	if !ok || s != "public" || n != "orders_status_idx" {
		t.Fatalf("default %q.%q", s, n)
	}
	const create = `CREATE INDEX CONCURRENTLY "Report" ON "Sales"."Orders" ("Status")`
	for _, undo := range []string{`DROP INDEX CONCURRENTLY "Sales".Report`,
		`DROP INDEX CONCURRENTLY sales."Report"`} {
		if err := rollbackTargetsCreatedIndex(create, undo); !errors.Is(err, ErrVerificationUnavailable) {
			t.Fatalf("different quoted object accepted: %s %v", undo, err)
		}
	}
}
