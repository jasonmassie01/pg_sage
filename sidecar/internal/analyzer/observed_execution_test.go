package analyzer

import (
	"fmt"
	"strings"
	"testing"
)

// Measurements are read from immutable captures. Parallel subtests share no
// state. The hosted native-plan test supplies the real PostgreSQL plans.
func heapObservation(fetches string, rows, loops int) []byte {
	return []byte(fmt.Sprintf(`[{"Plan":{"Node Type":"Append","Plans":[
  {"Node Type":"Seq Scan","Relation Name":"history"},
  {"Node Type":"Index Only Scan","Relation Name":"events","Index Name":"by_hour",
  "Actual Rows":%d,"Actual Loops":%d,"Heap Fetches":%s}]}}]`, rows, loops, fetches))
}

func workerObservation(node string, planned int, launched string) []byte {
	return []byte(fmt.Sprintf(`[{"Plan":{"Node Type":"%s","Actual Loops":1,
 "Workers Planned":%d,"Workers Launched":%s,
 "Plans":[{"Node Type":"Seq Scan","Parallel Aware":true,"Relation Name":"history"}]}}]`,
		node, planned, launched))
}

func TestObservedExecutionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after []byte
		words         []string
	}{
		{"heap", heapObservation("0", 800, 2), heapObservation("1207", 1600, 1),
			[]string{"index-only", "heap fetches", "0", "1207", "visibility map"}},
		{"workers", workerObservation("Gather", 4, "4"), workerObservation("Gather", 4, "1"),
			[]string{"workers", "launched", "4", "1", "availability"}},
		{"zero", workerObservation("Gather Merge", 3, "2"), workerObservation("Gather Merge", 3, "0"),
			[]string{"workers", "launched", "3", "2", "0", "availability"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := observedPair()
			p.PreviousPlan, p.CurrentPlan = tc.before, tc.after
			p.CurrentTime = 18
			f := observedFinding(t, p)
			if f.Detail["plan_changed"] != false || f.Detail["time_ratio"] != 1.5 ||
				f.Detail["execution_change"] == nil || f.Severity != "warning" {
				t.Fatalf("incorrect timing or shape: %v", f.Detail)
			}
			prompt := strings.ToLower(buildPlanNarrativePrompt(f))
			for _, word := range tc.words {
				if !strings.Contains(strings.ToLower(f.Recommendation), word) ||
					!strings.Contains(prompt, word) {
					t.Errorf("missing %q in %s or %s", word, f.Recommendation, prompt)
				}
			}
			if strings.Contains(f.Recommendation, "caused by") || !strings.Contains(f.Title, "18.000 ms") {
				t.Fatalf("misleading claim: %s %s", f.Title, f.Recommendation)
			}
		})
	}
}

func TestObservedExecutionQuiet(t *testing.T) {
	w := workerObservation("Gather", 3, "3")
	h := heapObservation("10", 100, 2)
	for _, tc := range []struct {
		label         string
		before, after []byte
	}{
		{"same_rate", h, heapObservation("100", 200, 10)},
		{"better_rate", h, heapObservation("90", 1000, 2)},
		{"never_run", h, heapObservation("90", 100, 0)},
		{"negative", heapObservation("-1", 100, 2), heapObservation("180", 100, 2)},
		{"missing_heap", heapObservation("null", 100, 2), heapObservation("180", 100, 2)},
		{"counter_type", heapObservation(`"0"`, 100, 2), heapObservation("180", 100, 2)},
		{"different_scan", h, []byte(strings.Replace(
			string(heapObservation("180", 100, 2)), "Index Only Scan", "Index Scan", 1))},
		{"no_worker_sample", w, workerObservation("Gather", 3, "null")},
		{"fractional", w, workerObservation("Gather", 3, "1.2")},
		{"negative_worker", w, workerObservation("Gather", 3, "-1")},
		{"impossible", workerObservation("Gather", 3, "4"), workerObservation("Gather", 3, "0")},
		{"already_short", workerObservation("Gather", 3, "1"), workerObservation("Gather", 3, "1")},
		{"planned_less", w, workerObservation("Gather", 1, "1")},
		{"nothing", nil, nil},
		{"truncated", w, []byte("[{")},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()
			p := observedPair()
			p.PreviousPlan, p.CurrentPlan = tc.before, tc.after
			if tc.label == "different_scan" {
				f := observedFinding(t, p)
				if _, exists := f.Detail["execution_change"]; exists {
					t.Fatal("matched unrelated scans")
				}
			} else if out := rulePlanRegression([]planPair{p}); len(out) != 0 {
				t.Fatal(out[0].Recommendation)
			}
		})
	}
}

func TestObservedExecutionTimeGates(t *testing.T) {
	t.Parallel()
	for _, times := range [][2]float64{{0, 100}, {12, 0}, {2, 3}, {12, 17.999}, {12, 12}, {12, 5}} {
		p := observedPair()
		p.PreviousTime, p.CurrentTime = times[0], times[1]
		p.PreviousPlan, p.CurrentPlan = heapObservation("0", 900, 1), heapObservation("701", 900, 1)
		if out := rulePlanRegression([]planPair{p}); len(out) > 0 {
			t.Fatalf("timing %v generated %s", times, out[0].Title)
		}
	}
}

func TestObservedExecutionIgnoresForeignCounters(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.PreviousPlan = heapObservation("0", 900, 1)
	p.CurrentPlan = []byte(strings.Replace(string(p.PreviousPlan), "Index Only Scan", "Seq Scan", 1))
	p.CurrentPlan = []byte(strings.Replace(string(p.CurrentPlan), `"Heap Fetches":0`,
		`"Heap Fetches":"unavailable"`, 1))
	f := observedFinding(t, p)
	if f.Detail["plan_changed"] != true || !strings.Contains(f.Recommendation, "sequential") {
		t.Fatalf("invalid optional data hid a plan change: %s", f.Recommendation)
	}
}

// An incidental counter change must not hide a large cardinality error.
func TestObservedExecutionConcurrentEvidence(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.CurrentCost = 2 * p.PreviousCost
	plan := func(fetches string) []byte {
		s := string(heapObservation(fetches, 1000000, 1))
		return []byte(strings.Replace(s, `"Actual Rows"`, `"Plan Rows":400,"Actual Rows"`, 1))
	}
	p.PreviousPlan, p.CurrentPlan = plan("0"), plan("1")
	f := observedFinding(t, p)
	if !strings.Contains(f.Recommendation, "400") || !strings.Contains(f.Recommendation, "1000000") ||
		!strings.Contains(f.Recommendation, "statistics") {
		t.Fatalf("lost estimate mismatch: %s", f.Recommendation)
	}
}

// Both the short summary and the supporting evidence are consumed by the UI.
func TestObservedExecutionEstimateAndWorkers(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.PreviousPlan = workerObservation("Gather", 2, "2")
	p.CurrentPlan = workerObservation("Gather", 2, "0")
	attach := func(raw []byte) []byte {
		return []byte(strings.Replace(string(raw), `"Parallel Aware"`,
			`"Actual Loops":1,"Plan Rows":200,"Actual Rows":4000,"Parallel Aware"`, 1))
	}
	p.PreviousPlan, p.CurrentPlan = attach(p.PreviousPlan), attach(p.CurrentPlan)
	f := observedFinding(t, p)
	evidence, ok := f.Detail["execution_change"].(string)
	if !ok || !strings.Contains(evidence, "launched 0 of 2") ||
		!strings.Contains(evidence, "down from 2 of 2") ||
		!strings.HasSuffix(f.Recommendation, evidence) {
		t.Fatalf("incomplete worker evidence: %q, %q", f.Recommendation, evidence)
	}
	if !strings.HasPrefix(f.Recommendation, "Postgres expected 200 rows per loop and saw 4000.") {
		t.Fatalf("estimate mismatch must come first: %s", f.Recommendation)
	}
}
