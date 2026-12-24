package retention

import (
	"slices"
	"testing"
)

// Families are composed in dependency order. Check both an unconfigured
// retention period and the boundary where both cooldown predicates apply.
// Database-level deletes are covered separately in analyze_cooldown_db_test.
func TestPurgeFamiliesKeepBothReceiptsBeforeDecisions(t *testing.T) {
	for _, days := range []int{0, 1, 2} {
		cfg := allDays(days)
		cfg.Tuner.AnalyzeCooldownMinutes = 60
		var tables []string
		for _, r := range purgeRules(cfg) {
			tables = append(tables, r.table)
			if r.table == "action_log" || r.table == "execution_attempt" {
				if r.days != days || (r.analyzeMinutes == 60) != (days == 1) {
					t.Fatalf("days=%d, %s purge=%d, cooldown=%d", days, r.table, r.days,
						r.analyzeMinutes)
				}
			}
		}
		prev := -1
		for _, key := range []string{"snapshots", "approval_card_deliveries",
			"execution_attempt", "action_log", "decision", "ask_conversations",
			"auth_audit", "query_rollup_hourly", "review_pack_hold", "workload_packs"} {
			at := slices.Index(tables, key)
			if at <= prev {
				t.Fatalf("days=%d: missing or misplaced %s in %v", days, key, tables)
			}
			prev = at
		}
	}
}
