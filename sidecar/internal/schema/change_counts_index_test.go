package schema

import (
	"strings"
	"testing"
)

func TestChangeCountsIndexesUpgrade(t *testing.T) {
	step := pinnedMigration(t, 232, "ddlChangeCountsIndexes")
	for _, name := range []string{"idx_action_log_change_counts",
		"idx_action_outcome_change_counts", "idx_action_log_finding_page"} {
		without, ok := deferredVariant(step, []string{name})
		if !ok || strings.Contains(without.sql, name) || !isDeferredIndex(name) ||
			!strings.Contains(without.sql, "INCLUDE") {
			t.Fatalf("cannot defer only %s: %s", name, without.sql)
		}
	}
	pool, ctx := requireDB(t)
	for range 2 {
		bootstrapWithRetry(t, ctx, pool)
	}
	for name, want := range map[string][]string{
		"idx_action_log_finding_page": {"(finding_id, executed_at DESC, id DESC)",
			"finding_id IS NOT NULL"},
		"idx_action_log_change_counts": {"(executed_at, id) INCLUDE (outcome, approved_by, measured_at)",
			"outcome <> 'failed'"},
		"idx_action_outcome_change_counts": {"(action_log_id) INCLUDE (verdict, decided_at)",
			"verdict <> 'pending'"},
	} {
		var def string
		err := pool.QueryRow(ctx, "SELECT pg_get_indexdef(to_regclass('sage.' || $1))", name).Scan(&def)
		if err != nil || !strings.Contains(def, want[0]) || !strings.Contains(def, want[1]) {
			t.Errorf("%s has %q, want %q: %v", name, def, want, err)
		}
	}
}
