//go:build cgo

package migration

import (
	"strings"
	"testing"
)

// These shapes are classified by the native parser only. Scope is local to each review.
func TestLockScopeIndexAndPartition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ ddl, want string }{
		{"DROP INDEX ix_orders", ""},
		{"DROP INDEX IF EXISTS ix_orders", ""},
		{`DROP INDEX "app.ix_orders"`, ""},
		{"REINDEX INDEX ix_orders", ""},
		{"ALTER TABLE app.orders DETACH PARTITION old_orders", ""},
		{"DROP INDEX app.ix_orders", "DROP INDEX CONCURRENTLY app.ix_orders;"},
		{"REINDEX INDEX app.ix_orders", "REINDEX INDEX CONCURRENTLY app.ix_orders;"},
		{"ALTER TABLE app.orders DETACH PARTITION app.old_orders",
			"DETACH PARTITION app.old_orders CONCURRENTLY;"},
	} {
		s := scopeReview(t, nil, "SET search_path=tenant;"+tc.ddl)
		if s.Verdict == VerdictSafe || len(s.Hazards) != 1 ||
			(tc.want == "" && (s.GuardedRewrite != "" || s.Note == "")) ||
			(tc.want != "" && !strings.Contains(s.GuardedRewrite, tc.want)) {
			t.Errorf("wrong standalone advice after path change for %q: %+v", tc.ddl, s)
		}
	}
}
