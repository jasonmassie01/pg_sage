package analyzer

import (
	"strings"
	"testing"
	"time"
)

// Independent in-memory pairs. Integration, input cancellation and the original
// one-sided cost report are covered by the cache and plan hash tests.
func TestObservedPlanMissingMeasurements(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.CurrentTime, p.CurrentCost = 0, 5000
	p.PreviousAt, p.CurrentAt = time.Unix(70, 0), time.Unix(69, 0)
	if rulePlanRegression([]planPair{p}) != nil {
		t.Error("reversed cost samples reported as an increase")
	}
	p.PreviousAt, p.QueryID = time.Unix(66, 0), 0
	if rulePlanRegression([]planPair{p}) != nil {
		t.Error("missing query identity attributed a regression")
	}
	p.QueryID, p.PreviousPlan = 183, []byte("broken")
	f := observedFinding(t, p)
	if _, ok := f.Detail["plan_changed"]; ok ||
		!strings.Contains(strings.ToLower(f.Recommendation), "capture") {
		t.Errorf("missing plan should request a new capture, got %q", f.Recommendation)
	}
}

func TestObservedPlanReorderedInputs(t *testing.T) {
	t.Parallel()
	const left = `{"Node Type":"Seq Scan","Relation Name":"left_side"}`
	const right = `{"Node Type":"Seq Scan","Relation Name":"right_side"}`
	const first = `[{"Plan":{"Node Type":"Nested Loop","Plans":[`
	p := observedPair()
	p.PreviousPlan = []byte(first + left + "," + right + "]}}]")
	p.CurrentPlan = []byte(first + right + "," + left + "]}}]")
	// No scan disappeared. A different input order does not prove partition trouble.
	for _, f := range rulePlanRegression([]planPair{p}) {
		if strings.Contains(f.Recommendation, "target changed") ||
			strings.Contains(f.Recommendation, "partition") {
			t.Errorf("misattributed join order: %s", f.Recommendation)
		}
	}
	for _, tc := range []struct{ before, after, wrong string }{
		{"Gather", "Gather Merge", "lost"},
		{"Sort", "Incremental Sort", "added"},
	} {
		p.PreviousPlan = makePlanJSON(t, map[string]any{"Node Type": tc.before})
		p.CurrentPlan = makePlanJSON(t, map[string]any{"Node Type": tc.after})
		f := observedFinding(t, p)
		if strings.Contains(f.Recommendation, tc.wrong) ||
			!strings.Contains(f.Recommendation, tc.after) {
			t.Errorf("changed method ignored: %s", f.Recommendation)
		}
	}
}

func TestObservedPlanSameShapeNarration(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.CurrentPlan = diskSortPlan(t)
	p.PreviousPlan = []byte(strings.Replace(string(p.CurrentPlan), "Disk", "Memory", 1))
	f := observedFinding(t, p)
	if f.Detail["plan_changed"] != false || f.Detail["new_disk_spills"] != true ||
		!strings.Contains(buildPlanNarrativePrompt(f), "shape stayed the same") {
		t.Fatalf("narration lacks evidence for unchanged shape: %s", buildPlanNarrativePrompt(f))
	}
}

// The independent cost ratio survives an unreadable plan. A statement about
// new spills requires two readable, comparable plans.
func TestObservedPlanUnknownSpill(t *testing.T) {
	t.Parallel()
	for _, mixed := range []bool{false, true} {
		p := observedPair()
		p.PreviousTime, p.CurrentTime = 0, 0
		p.PreviousPlan, p.CurrentPlan = []byte("{"), diskSortPlan(t)
		if mixed {
			p.PreviousPlan = dayPlan("20261106", "800")
			p.Roots = dayRoots{missing: "events_p20261106"}
		}
		p.CurrentCost = 1400
		if len(rulePlanRegression([]planPair{p})) != 0 {
			t.Errorf("mixed=%v: unknown prior spill triggered a structural warning", mixed)
		}
		p.CurrentCost = 2400
		f := observedFinding(t, p)
		for _, k := range []string{"plan_changed", "new_disk_spills", "node_changes"} {
			if _, present := f.Detail[k]; present {
				t.Errorf("mixed=%v: unsupported comparison %q", mixed, k)
			}
		}
		prompt := buildPlanNarrativePrompt(f)
		if strings.Contains(prompt, "New disk spills") || !strings.Contains(prompt, "unknown") {
			t.Errorf("mixed=%v: missing comparison not identified", mixed)
		}
	}
}
