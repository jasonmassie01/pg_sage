package analyzer

import (
	"strings"
	"testing"
)

// These in-memory trees exercise both finding paths. The existing cache test
// covers database integration. Neither caller owns shared mutable state.
const mixedSorts = `[{"Plan":{"Node Type":"Merge Join","Plans":[
    {"Node Type":"Sort","Sort Space Type":"Memory","Plans":[{"Node Type":"Seq Scan"}]},
    {"Node Type":"Sort","Sort Space Type":"Disk","Plans":[{"Node Type":"Seq Scan"}]}
]}}]`

func TestPlanSummaryBranches(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.PreviousPlan = []byte(strings.Replace(mixedSorts, "Disk", "Memory", 1))
	p.CurrentPlan = []byte(mixedSorts)
	for _, timed := range []bool{true, false} {
		if !timed {
			p.PreviousTime, p.CurrentTime = 0, 0
			p.CurrentCost = 1.5 * p.PreviousCost
		}
		f := observedFinding(t, p)
		for _, field := range []string{"previous_summary", "current_summary"} {
			if got := f.Detail[field]; got != "Merge Join → Sort → Seq Scan" {
				t.Errorf("timed=%v %s=%q, second branch must not label the first", timed, field, got)
			}
		}
		if f.Detail["new_disk_spills"] != true || f.Detail["plan_changed"] != false {
			t.Errorf("timed=%v lost second-branch spill or changed shape: %v", timed, f.Detail)
		}
		if timed && !strings.Contains(f.Recommendation, "sort spilled") {
			t.Errorf("missing whole-plan spill advice: %q", f.Recommendation)
		}
	}
}

func TestPlanSummarySingleChain(t *testing.T) {
	t.Parallel()
	const chain = `[{"Plan":{"Node Type":"Sort","Sort Space Type":"Disk","Plans":[
        {"Node Type":"Sort","Sort Space Type":"Memory","Plans":[
            {"Node Type":"Hash","Hash Batches":2}]}]}}]`
	for _, tc := range []struct {
		in, summary string
		spill       bool
	}{
		{chain, "Sort (Disk) → Sort → Hash", true},
		{strings.Replace(chain, "Disk", "Memory", 1), "Sort → Sort → Hash", true},
		{"", "", false},
		{`[{"Plan":{"Node Type":"Hash","Hash Batches":1}}]`, "Hash", false},
		{`[{"Plan":{"Node Type":"Hash","Hash Batches":2}}]`, "Hash", true},
		{`[{"Plan":{"Node Type":"Sort"}}]`, "Sort", false},
		{`[{"Plan":{"Node Type":"Sort","Sort Space Type":true}}]`, "", false},
		{`[{"Plan":{"Node Type":"Sort"}},{"Plan":{"Node Type":"Sort"}}]`, "", false},
		{`[]`, "", false},
		{`{`, "", false},
	} {
		raw := []byte(tc.in)
		if got := buildPlanSummary(raw); got != tc.summary {
			t.Errorf("summary %q, want %q for %s", got, tc.summary, raw)
		}
		if got := hasDiskSpill(raw); got != tc.spill {
			t.Errorf("spill %t, want %t for %s", got, tc.spill, raw)
		}
	}
}

func TestPlanSummarySpillOrder(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.CurrentPlan = []byte(`[{"Plan":{"Node Type":"Append","Plans":[
        {"Node Type":"Hash","Hash Batches":2},
        {"Node Type":"Sort","Sort Space Type":"Disk"}]}}]`)
	f := observedFinding(t, p)
	if f.Detail["current_summary"] != "Append → Hash" ||
		f.Detail["new_disk_spills"] != true || !strings.Contains(f.Recommendation, "hash spilled") {
		t.Fatalf("first spill lost: %v, %s", f.Detail, f.Recommendation)
	}
	p.PreviousPlan = p.CurrentPlan
	if fs := rulePlanRegression([]planPair{p}); len(fs) != 0 {
		t.Fatalf("claimed an existing spill was new: %v", fs)
	}
}
