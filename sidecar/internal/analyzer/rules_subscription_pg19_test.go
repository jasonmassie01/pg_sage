package analyzer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Exercise the persisted snapshot contract, including older payloads. RuleExtras
// belongs to a single analyzer loop. Concurrent reads of the same extras do not apply.
func pg19Sub(t *testing.T, apply, table, sequence int64) collector.SubscriptionInfo {
	t.Helper()
	data := fmt.Sprintf(`{"name":"inventory","enabled":true,"apply_error_count":%d,
		"sync_table_error_count":%d,"sync_seq_error_count":%d,
		"conflicts":{"confl_insert_exists":4}}`, apply, table, sequence)
	var s collector.SubscriptionInfo
	if err := json.Unmarshal([]byte(data), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func pg19SubFindings(ex *RuleExtras, s collector.SubscriptionInfo) []Finding {
	return ruleSubscriptionErrors(subSnap(subT0, s), nil, phase2Config(), ex)
}

func TestPG19SubscriptionSyncFailure(t *testing.T) {
	for _, tc := range []struct {
		source          string
		table, sequence int64
	}{
		{"sequence", 2, 5}, {"table", 3, 4},
	} {
		t.Run(tc.source, func(t *testing.T) {
			ex := &RuleExtras{}
			if got := pg19SubFindings(ex, pg19Sub(t, 7, 2, 4)); len(got) != 0 {
				t.Fatalf("first observation was treated as a new incident: %+v", got)
			}
			gap := &collector.Snapshot{Unavailable: map[string]string{"subscriptions": "denied"}}
			if got := ruleSubscriptionErrors(gap, nil, phase2Config(), ex); len(got) != 0 {
				t.Fatalf("unread cycle produced a finding: %+v", got)
			}
			s := pg19Sub(t, 7, tc.table, tc.sequence)
			got := pg19SubFindings(ex, s)
			if len(got) != 1 || got[0].Severity != "warning" ||
				got[0].ObjectIdentifier != "subscription:inventory" {
				t.Fatalf("wanted one sync warning after the gap, got %+v", got)
			}
			f := got[0]
			if f.Detail["error_count_delta"] != int64(1) || f.Detail["error_count"] != int64(14) ||
				f.Detail["sync_table_error_count"] != tc.table ||
				f.Detail["sync_seq_error_count"] != tc.sequence {
				t.Errorf("incorrect delta, count or sync breakdown: %v", f.Detail)
			}
			checkSyncAdvice(t, f, tc.source)
			if repeat := pg19SubFindings(ex, s); len(repeat) != 0 {
				t.Fatalf("unchanged counters repeated a warning: %+v", repeat)
			}
		})
	}
}

func checkSyncAdvice(t *testing.T, f Finding, source string) {
	t.Helper()
	title := strings.ToLower(f.Title)
	if !strings.Contains(title, source) || strings.Contains(title, "apply worker failing") {
		t.Errorf("title %q must distinguish the affected %s worker", f.Title, source)
	}
	sql, _ := f.Detail["manual_sql"].(string)
	if f.RecommendedSQL != "" || f.ActionRisk != "high_risk" || f.Recommendation == "" ||
		strings.Contains(strings.ToUpper(sql), " SKIP") {
		t.Errorf("sync failure must remain advisory with no SKIP template: %+v", f)
	}
}

func TestPG19SubscriptionDisabledAfterSequenceError(t *testing.T) {
	s := pg19Sub(t, 0, 0, 1)
	s.Enabled = false
	got := pg19SubFindings(&RuleExtras{}, s)
	if len(got) != 1 || got[0].Severity != "critical" ||
		got[0].Detail["error_count"] != int64(1) || got[0].RecommendedSQL != "" {
		t.Fatalf("disabled subscription with sequence errors needs critical advice: %+v", got)
	}
	if _, present := got[0].Detail["error_count_delta"]; present {
		t.Fatalf("cannot claim a delta before a baseline: %v", got[0].Detail)
	}
	if !strings.Contains(strings.ToLower(got[0].Recommendation), "sequence") {
		t.Errorf("remedy must cover sequence synchronization: %s", got[0].Recommendation)
	}
}

func TestPG19SubscriptionCountersAfterReset(t *testing.T) {
	ex := &RuleExtras{}
	pg19SubFindings(ex, pg19Sub(t, 5, 2, 1))
	// An equal total can still conceal a reset and a new sequence failure.
	got := pg19SubFindings(ex, pg19Sub(t, 0, 0, 8))
	if len(got) != 1 || got[0].Detail["error_count_delta"] != int64(8) {
		t.Fatalf("wanted the actual post-reset error count, got %+v", got)
	}
	checkSyncAdvice(t, got[0], "sequence")
	if got := pg19SubFindings(ex, pg19Sub(t, 0, 0, 0)); len(got) != 0 {
		t.Fatalf("reset without errors triggered a warning: %+v", got)
	}
}

func TestPG19SubscriptionSyncAndApplyInOneCycle(t *testing.T) {
	ex := &RuleExtras{}
	pg19SubFindings(ex, pg19Sub(t, 4, 1, 0))
	got := pg19SubFindings(ex, pg19Sub(t, 5, 2, 3))
	if len(got) != 1 || got[0].Detail["error_count_delta"] != int64(5) ||
		got[0].Detail["error_count"] != int64(10) {
		t.Fatalf("mixed errors should produce one finding without conflict duplication: %+v", got)
	}
	if got[0].RecommendedSQL != "" || got[0].Detail["manual_sql"] != nil {
		t.Errorf("no SQL shortcut for mixed errors: %+v", got[0])
	}
}

func TestPG19SubscriptionLegacyTableSync(t *testing.T) {
	ex := &RuleExtras{}
	s := liveSub("legacy", 0)
	pg19SubFindings(ex, s)
	s.SyncErrorCount = i64(2)
	got := pg19SubFindings(ex, s)
	if len(got) != 1 || got[0].Detail["sync_error_count"] != int64(2) {
		t.Fatalf("legacy sync counter missing: %+v", got)
	}
	checkSyncAdvice(t, got[0], "table")
}

func TestPG19SubscriptionMissingCountersKeepPriorSignal(t *testing.T) {
	ex := &RuleExtras{}
	pg19SubFindings(ex, pg19Sub(t, 0, 0, 2))
	ex.takeUndecided()
	missing := collector.SubscriptionInfo{Name: "inventory", Enabled: true}
	if got := pg19SubFindings(ex, missing); len(got) != 0 {
		t.Fatalf("unmeasured row triggered a new warning: %+v", got)
	}
	held := ex.takeUndecided()["subscription_errors"]
	if len(held) != 1 || held[0] != "subscription:inventory" {
		t.Errorf("missing counters must not resolve an existing finding: %v", held)
	}
	got := pg19SubFindings(ex, pg19Sub(t, 0, 0, 3))
	if len(got) != 1 || got[0].Detail["error_count_delta"] != int64(1) {
		t.Fatalf("baseline lost across a missing stats row: %+v", got)
	}
}

func TestPG19SubscriptionEqualAfterStatsReset(t *testing.T) {
	ex := &RuleExtras{}
	for i, day := range []int{12, 12, 13} {
		s := pg19Sub(t, 0, 0, 1)
		stamp := fmt.Sprintf(`{"stats_reset":"2026-12-%dT03:04:05Z"}`, day)
		if err := json.Unmarshal([]byte(stamp), &s); err != nil {
			t.Fatal(err)
		}
		got := pg19SubFindings(ex, s)
		if i < 2 {
			if len(got) != 0 {
				t.Fatalf("same epoch, no new errors: %+v", got)
			}
			continue
		}
		if len(got) != 1 || got[0].Detail["error_count_delta"] != int64(1) {
			t.Fatalf("same count in a new epoch needs a fresh warning: %+v", got)
		}
	}
}

func TestPG19SubscriptionInvalidCountersCannotAuthorizeAdvice(t *testing.T) {
	for _, data := range []string{
		`{"apply_error_count":9,"sync_seq_error_count":1}`,
		`{"apply_error_count":9,"sync_table_error_count":-1,"sync_seq_error_count":2}`,
		`{"apply_error_count":9223372036854775807,"sync_error_count":1}`,
	} {
		s := collector.SubscriptionInfo{Name: "inventory", Enabled: true}
		if err := json.Unmarshal([]byte(data), &s); err != nil {
			t.Fatal(err)
		}
		ex := &RuleExtras{}
		pg19SubFindings(ex, pg19Sub(t, 0, 0, 0))
		ex.takeUndecided()
		if got := pg19SubFindings(ex, s); len(got) != 0 {
			t.Errorf("invalid counters %s produced advice: %+v", data, got)
		}
		if held := ex.takeUndecided()["subscription_errors"]; len(held) != 1 {
			t.Errorf("unreliable counters %s should keep prior finding open", data)
		}
	}
}
