package analyzer

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Pure transformations of the current cycle's known evidence.
func TestPrioritiesReflectObservedConsequences(t *testing.T) {
	got := prioritize([]Finding{
		{Category: "unsafe_writes", Severity: "info"},
		{Category: "cleanup_switched_off", ObjectType: "table"},
		{Category: "inactive_slot", Severity: "warning", Detail: map[string]any{"retained_bytes": int64(3 << 30)}},
		{Category: "inactive_slot", Severity: "critical", Title: "WAL already lost"},
		{Category: "connection_leak", Detail: map[string]any{"idle_duration": "00:30:00"}},
		{Category: "wraparound_freeze", Severity: "critical", Detail: map[string]any{
			"xid_age": int64(500000000), "freeze_max_age": int64(200000000)}},
		{Category: "unused_index", Title: "No scans in 35 days"},
		{Category: "high_total_time", Severity: "critical"},
	})
	if len(got) != 7 {
		t.Fatalf("unexpected priorities %+v", got)
	}
	for i, c := range []struct{ level, why string }{
		{"now", "power cut"}, {"plan", "table"}, {"plan", "3 GB"}, {"now", "WAL already lost"},
		{"plan", "left its work open"}, {"plan", "Cleanup is far behind"}, {"tidy", "No scans"},
	} {
		why, _ := got[i].Detail["why"].(string)
		if got[i].Detail["urgency"] != c.level || !strings.Contains(why, c.why) {
			t.Errorf("row %d: %+v", i, got[i])
		}
	}
}

func TestAbsentStoredStatisticsUseMeasuredRows(t *testing.T) {
	s := &collector.Snapshot{Tables: []collector.TableStats{
		{SchemaName: "app", RelName: "big", StatsState: "absent", RelTuples: 10000},
		{SchemaName: "app", RelName: "small", StatsState: "absent", RelTuples: 9999},
	}}
	got := ruleStaleStatisticsAt(s, phase2Config(), time.Now())
	if len(got) != 1 || got[0].ObjectIdentifier != "app.big" ||
		got[0].Detail["horizon"] != "this week" || got[0].Detail["urgency"] != "plan" {
		t.Fatal(got)
	}
}
