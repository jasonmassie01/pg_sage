package executor

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

func TestAnalyzeProofSizeBoundaries(t *testing.T) {
	const mb = 1 << 20
	for _, tt := range []struct {
		size, cap int64
		blocked   bool
	}{
		{0, 1, false}, {mb - 1, 1, false}, {mb, 1, false}, {mb + 1, 1, true},
		{2 * mb, 1, true}, {2 * mb, 0, false}, {1 << 62, 1 << 62, false},
	} {
		if exceedsAnalyzeSize(tt.size, tt.cap) != tt.blocked {
			t.Fatalf("wrong size verdict for %+v", tt)
		}
	}
}

func TestAnalyzeProofSingleStatement(t *testing.T) {
	const quoted = `"warehouse"."a,b (hot)"""`
	for sql, want := range map[string]string{
		"": "", "ANALYZE": "", "ANALYZE;": "", "ANALYZE t, u": "",
		"ANALYZE public.t (a)": "", "ANALYZE (SKIP_LOCKED) public.t": "",
		"ANALYZE public.t; SELECT 1": "", "EXPLAIN ANALYZE SELECT 1": "",
		"ANALYZE " + quoted + ";": quoted, "analyze VERBOSE public.t;": "public.t",
	} {
		if got := analyzeRelation(sql); got != want {
			t.Fatalf("analyzeRelation(%q)=%q, want %q", sql, got, want)
		}
	}
}

func TestAnalyzeProofEmptyOrCancelled(t *testing.T) {
	e := &Executor{logFn: nopLog}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := e.admitAnalyze(ctx, "ANALYZE public.t", "public.t", nil, ActionPolicyDecision{})
	if got != nil || !errors.Is(err, ErrActionWithheld) || !errors.Is(err, errAnalyzeGuard) {
		t.Fatalf("empty executor admitted action, got=%v error=%v", got, err)
	}
	var p *analyzeExecution
	var o verify.Outcome
	p.judge(&o)
	if o.Verdict != verify.OutcomeUnverifiable || o.Reason == "" {
		t.Fatalf("empty proof received credit %+v", o)
	}
}

func TestAnalyzeProofOneAdmissionAtATime(t *testing.T) {
	const key = "exclusive-analysis"
	var group sync.WaitGroup
	results := make(chan bool, 24)
	for range cap(results) {
		group.Add(1)
		go func() {
			defer group.Done()
			results <- reserveAnalyze(key, 1)
		}()
	}
	group.Wait()
	close(results)
	defer releaseAnalyze(key)
	var admitted int
	for granted := range results {
		if granted {
			admitted++
		}
	}
	if admitted != 1 || !checkAnalyzeCooldown(key, 1) {
		t.Fatalf("reserved %d simultaneous ANALYZE operations on one table", admitted)
	}
}

func freshAnalyzeExecution() analyzeExecution {
	now := time.Unix(1800000000, 100)
	before := analyzeSample{analyzeTarget: analyzeTarget{Database: 5, Relation: 8, Node: 3},
		Count: 1, Mods: 40, Postmaster: now.Add(-time.Hour), At: now}
	after := before
	last := now.Add(time.Second)
	after.Count, after.Mods, after.Last = 2, 20, &last
	after.At = last.Add(time.Second)
	return analyzeExecution{Before: before, After: after, Finished: last, Verified: true}
}

func TestAnalyzeProofDecisionNeedsIsolatedExecution(t *testing.T) {
	p := freshAnalyzeExecution()
	var o verify.Outcome
	p.judge(&o)
	if o.Verdict != verify.OutcomeImproved || o.Observed.Before != 40 || o.Observed.After != 20 {
		t.Fatalf("verified 50%% reduction must be improved, got %+v", o)
	}
	p.After.Mods = 21
	p.judge(&o)
	if o.Verdict != verify.OutcomeNeutral || o.Observed.After != 21 {
		t.Fatalf("verified smaller reduction must be neutral, got %+v", o)
	}
	for name, change := range map[string]func(*analyzeExecution){
		"no receipt":        func(p *analyzeExecution) { p.Verified = false },
		"member":            func(p *analyzeExecution) { p.After.Database++ },
		"replacement":       func(p *analyzeExecution) { p.After.Relation++ },
		"rewrite":           func(p *analyzeExecution) { p.After.Node++ },
		"restart":           func(p *analyzeExecution) { p.After.Postmaster = p.After.At },
		"reset":             func(p *analyzeExecution) { p.After.Reset = &p.After.At },
		"other session":     func(p *analyzeExecution) { p.After.Count++ },
		"automatic":         func(p *analyzeExecution) { p.After.Auto++ },
		"missing timestamp": func(p *analyzeExecution) { p.After.Last = nil },
		"too late":          func(p *analyzeExecution) { p.After.Last = &p.After.At },
		"stale sample":      func(p *analyzeExecution) { p.After.At = p.Before.At },
		"missing baseline":  func(p *analyzeExecution) { p.Before.Mods = -1 },
		"skip":              func(p *analyzeExecution) { p.After.Count-- },
	} {
		p := freshAnalyzeExecution()
		change(&p)
		var o verify.Outcome
		p.judge(&o)
		if o.Verdict != verify.OutcomeUnverifiable || o.Reason == "" {
			t.Fatalf("unexpected credit for %s: %+v", name, o)
		}
	}
}
