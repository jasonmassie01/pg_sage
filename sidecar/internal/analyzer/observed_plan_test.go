package analyzer

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func observedPair() planPair {
	return planPair{QueryID: 183, PreviousPlan: []byte(idxPlan), CurrentPlan: []byte(seqPlan),
		PreviousCost: 800, CurrentCost: 300, PreviousTime: 12, CurrentTime: 900}
}

func observedFinding(t *testing.T, p planPair) Finding {
	t.Helper()
	out := rulePlanRegression([]planPair{p})
	if len(out) != 1 {
		t.Fatalf("got %d findings for two measured captures, want 1", len(out))
	}
	f := out[0]
	if f.ObjectIdentifier != "queryid:183" || f.Category != "plan_regression" ||
		f.RecommendedSQL != "" || f.ActionRisk != "" {
		t.Fatalf("unexpected target, category or proposed change: %q", f.Title)
	}
	if _, err := json.Marshal(f.Detail); err != nil {
		t.Fatalf("cannot store evidence: %v", err)
	}
	return f
}

func TestObservedPlanLowerEstimate(t *testing.T) {
	t.Parallel()
	p := observedPair()
	f := observedFinding(t, p)
	for k, want := range map[string]any{"previous_ms": 12.0, "current_ms": 900.0,
		"time_ratio": 75.0, "cost_ratio": 0.375, "plan_changed": true} {
		if got := f.Detail[k]; got != want {
			t.Errorf("%s=%v, want %v", k, got, want)
		}
	}
	body := strings.ToLower(f.Title + " " + f.Recommendation)
	for _, term := range []string{"75.0x", "12", "900", "ms", "index", "sequential", "filter"} {
		if !strings.Contains(body, term) {
			t.Errorf("missing %q in %q", term, body)
		}
	}
	prompt := buildPlanNarrativePrompt(f)
	if f.Severity != "critical" || strings.Contains(body, "cost increase") ||
		strings.Contains(prompt, "Cost increase:") || !strings.Contains(prompt, "75.0x") {
		t.Fatalf("wrong evidence: %s, %s", f.Severity, prompt)
	}
	if regressionOf(p) != nil {
		t.Fatal("time-only advice became an automatic proposal candidate")
	}
}

func TestObservedPlanQuiet(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*planPair){
		"faster":     func(p *planPair) { p.CurrentCost, p.CurrentTime = 4000, 1 },
		"flat":       func(p *planPair) { p.CurrentCost, p.CurrentTime = 4000, 12 },
		"below":      func(p *planPair) { p.CurrentTime = 17.999 },
		"small":      func(p *planPair) { p.PreviousTime, p.CurrentTime = .005, .99 },
		"negative":   func(p *planPair) { p.PreviousTime, p.CurrentCost = -1, 4000 },
		"nan":        func(p *planPair) { p.CurrentTime, p.CurrentCost = math.NaN(), 4000 },
		"inf":        func(p *planPair) { p.CurrentCost = math.Inf(1) },
		"overflow":   func(p *planPair) { p.PreviousTime = math.SmallestNonzeroFloat64 },
		"bad json":   func(p *planPair) { p.CurrentCost, p.CurrentPlan = 4000, []byte("{") },
		"empty":      func(p *planPair) { p.CurrentPlan = nil },
		"same shape": func(p *planPair) { p.CurrentPlan = p.PreviousPlan },
		"clock": func(p *planPair) {
			p.CurrentAt, p.PreviousAt = time.Unix(40, 0), time.Unix(41, 0)
		},
	} {
		p := observedPair()
		edit(&p)
		if out := rulePlanRegression([]planPair{p}); len(out) != 0 {
			t.Errorf("%s: false warning %q", name, out[0].Title)
		}
		if (name == "faster" || name == "flat") && regressionOf(p) != nil {
			t.Errorf("%s: faster or unchanged measured plan still treated as harmful", name)
		}
	}
}

func TestObservedPlanEvidence(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.CurrentTime = 18
	if f := observedFinding(t, p); f.Severity != "warning" || f.Detail["time_ratio"] != 1.5 {
		t.Fatalf("missed slowdown boundary: %s", f.Title)
	}
	p.PreviousPlan, p.CurrentPlan = memorySortPlan(t), diskSortPlan(t)
	f := observedFinding(t, p)
	step := strings.ToLower(f.Recommendation)
	if f.Detail["new_disk_spills"] != true || !strings.Contains(step, "disk") ||
		!strings.Contains(step, "sort") || strings.Contains(step, "alter system") {
		t.Fatalf("wrong spill explanation: %s", step)
	}
	p = observedPair()
	p.CurrentPlan = []byte(`[{"Plan":{"Node Type":"Nested Loop","Plans":[
		{"Node Type":"Seq Scan","Relation Name":"orders","Actual Loops":3,
		 "Plan Rows":2,"Actual Rows":5000}]}}]`)
	step = strings.ToLower(observedFinding(t, p).Recommendation)
	if !strings.Contains(step, "5000") || !strings.Contains(step, "statistic") ||
		strings.Contains(step, "15000") || strings.Contains(step, "caused by") {
		t.Fatalf("estimate error not explained per loop: %s", step)
	}
	p.CurrentPlan = []byte(strings.Replace(string(p.CurrentPlan), "Loops\":3", "Loops\":0", 1))
	if step := observedFinding(t, p).Recommendation; strings.Contains(step, "5000") {
		t.Fatalf("unexecuted node used as evidence: %s", step)
	}
}

func TestObservedPlanCostOnly(t *testing.T) {
	t.Parallel()
	p := observedPair()
	p.PreviousTime, p.CurrentTime, p.CurrentCost = 0, 0, 1600
	f := observedFinding(t, p)
	if _, timed := f.Detail["time_ratio"]; timed ||
		!strings.Contains(strings.ToLower(f.Title), "estimated") ||
		!strings.Contains(strings.ToLower(f.Recommendation), "time") {
		t.Fatalf("unmeasured runtime should be explicit: %s %s", f.Title, f.Recommendation)
	}
}

// The read-only analyzer consumes comparable captures. Test actual storage,
// source separation and lookup errors using the existing disposable fixture.
func TestObservedPlanFromCache(t *testing.T) {
	pool := phase2Pool(t)
	a, _ := recordingAnalyzer(t, pool, 7)
	cleanPlanPairs(t, pool)
	t.Cleanup(func() { cleanPlanPairs(t, pool) })
	const qid = planPairQueryBase + 453
	_, err := pool.Exec(t.Context(), `INSERT INTO sage.explain_cache
		(captured_at,queryid,plan_json,source,total_cost,execution_time) VALUES
		(now() - interval '3 hours',$1,$2::jsonb,'collector',900,12),
		(now() - interval '2 hours',$1,$3::jsonb,'autoexplain',220,850),
		(now() - interval '1 hour',$1,$3::jsonb,'collector',300,900)`,
		int64(qid), idxPlan, seqPlan)
	if err != nil {
		t.Fatalf("seed synthetic plan history: %v", err)
	}
	a.eval = newCycleEval()
	list, ok := a.loadPlanPairs(t.Context())
	if !ok {
		t.Fatal("plan capture read failed")
	}
	hits := 0
	for _, p := range list {
		if p.QueryID != qid {
			continue
		}
		hits++
		f := rulePlanRegression([]planPair{p})
		if len(f) != 1 || f[0].Detail["time_ratio"] != 75.0 || f[0].RecommendedSQL != "" {
			t.Fatal("missed the measured slowdown or mixed two capture sources")
		}
	}
	if hits != 1 {
		t.Fatalf("matched %d query histories, want one", hits)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if rows, ok := a.loadPlanPairs(ctx); ok || len(rows) != 0 {
		t.Fatalf("cancelled plan read returned %d pairs and complete=%v", len(rows), ok)
	}
}
