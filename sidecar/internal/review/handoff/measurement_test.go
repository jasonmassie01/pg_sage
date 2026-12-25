package handoff

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

var at = time.Date(2026, 12, 20, 10, 18, 0, 0, time.UTC)

func measured() *coordinator.View {
	end := at.Truncate(time.Hour)
	start := end.Add(-2 * time.Hour)
	recent := 250.0
	return &coordinator.View{RunID: 9007199254740997, RunIDText: "9007199254740997",
		State: "concluded", Objective: "query_regression", Revision: 3,
		Deadline: at.Add(time.Hour),
		Discovery: coordinator.Discovery{
			QueryID: "-9223372036854775808", Source: "sage.query_rollup_hourly",
			From: &start, To: &end, PriorExecMS: 500, RecentExecMS: &recent,
			PriorCalls: 500, Calls: 100, Ratio: 2.5, PriorPairs: 8, RecentPairs: 2,
		}}
}

func TestMeansSeparateWorkloadFromSlowdown(t *testing.T) {
	v := measured()
	got := Build("sale", v, at)
	c := got.Comparison
	if got.Database != "sale" || got.RunID != "9007199254740997" || c == nil ||
		c.QueryID != "-9223372036854775808" || c.PriorMS != 1 || c.RecentMS != 2.5 ||
		c.Ratio != 2.5 || !c.Doubled || c.TimeChangeMS != 150 || c.VolumeChangeMS != -400 ||
		c.PriorCalls != "500" || c.RecentCalls != "100" {
		t.Fatalf("misattributed -250ms total difference: %+v %+v", got, c)
	}
	if got.Owner != "operator" || got.Task != "inspect" || got.PlanID != "" {
		t.Fatalf("the increase alone cannot justify a plan: %+v", got)
	}
}

func TestThresholdsIncludeZeroAndDoNotRoundUp(t *testing.T) {
	for _, r := range []float64{0, 0.0001, 1, 1.99999, 2, 2.00001} {
		v := measured()
		d := &v.Discovery
		d.PriorCalls, d.Calls = 10, 10
		d.PriorExecMS, d.Ratio = 10, r
		*d.RecentExecMS = 10 * r
		b := Build("demo", v, at)
		if b.Comparison == nil || b.Comparison.Doubled != (r >= 2) ||
			(b.Owner == "none") != (r < 2) || b.Change != "held" {
			t.Fatalf("wrong boundary %v: %+v", r, b)
		}
	}
}

func TestRejectUnsupportedMeasurements(t *testing.T) {
	bad := []func(d *coordinator.Discovery){
		func(d *coordinator.Discovery) { d.QueryID = "0" },
		func(d *coordinator.Discovery) { d.QueryID = "0001" },
		func(d *coordinator.Discovery) { d.QueryID = "9223372036854775808" },
		func(d *coordinator.Discovery) { d.Source = "advice" },
		func(d *coordinator.Discovery) { d.From = nil },
		func(d *coordinator.Discovery) { d.To = nil },
		func(d *coordinator.Discovery) { *d.To = d.To.Add(time.Minute) },
		func(d *coordinator.Discovery) { *d.From = d.From.Add(-time.Hour) },
		func(d *coordinator.Discovery) { *d.From = d.From.Add(time.Hour); *d.To = d.To.Add(time.Hour) },
		func(d *coordinator.Discovery) {
			*d.From = d.From.Add(time.Minute)
			*d.To = d.To.Add(time.Minute)
		},
		func(d *coordinator.Discovery) { d.PriorCalls = 9 },
		func(d *coordinator.Discovery) { d.Calls = 9 },
		func(d *coordinator.Discovery) { d.PriorExecMS = 0 },
		func(d *coordinator.Discovery) { d.RecentExecMS = nil },
		func(d *coordinator.Discovery) { *d.RecentExecMS = -1 },
		func(d *coordinator.Discovery) { d.PriorPairs = 0 },
		func(d *coordinator.Discovery) { d.RecentPairs = 0 },
		func(d *coordinator.Discovery) { d.PriorExecMS = math.Inf(1) },
		func(d *coordinator.Discovery) { d.Ratio = math.NaN() },
		func(d *coordinator.Discovery) { *d.RecentExecMS = math.Inf(1) },
		func(d *coordinator.Discovery) { d.Ratio = 1.1 },
	}
	for i, mutate := range bad {
		v := measured()
		mutate(&v.Discovery)
		b := Build("demo", v, at)
		if b.Comparison != nil || b.Missing == "" || b.Owner == "none" || b.PlanID != "" {
			t.Errorf("accepted broken evidence %d: %+v", i, b)
		}
		if _, err := json.Marshal(b); err != nil {
			t.Error(i, err)
		}
	}
}

func TestContrastNormalizesCountersAndPreservesAlternatives(t *testing.T) {
	cases := []struct {
		c      coordinator.Contrast
		expect string
	}{
		{coordinator.Contrast{PriorRows: 500, RecentRows: 300, Plan: "unchanged"}, "rows per call"},
		{coordinator.Contrast{PriorTemp: 0, RecentTemp: 10}, "temporary"},
		{coordinator.Contrast{Plan: "changed", PriorReads: 20, RecentReads: 5}, "plan"},
		{coordinator.Contrast{PriorReads: 5000, RecentReads: 3000}, "reads per call"},
		{coordinator.Contrast{PriorRows: 500, RecentRows: 100, Plan: "unchanged"}, "contention"},
		{coordinator.Contrast{PriorTemp: -27, RecentTemp: 0, Plan: "INJECT"}, "contention"},
	}
	for _, tc := range cases {
		v := measured()
		v.Discovery.Contrast = &tc.c
		b := Build("sale", v, at)
		clue := strings.ToLower(b.Comparison.Check)
		if !strings.Contains(clue, tc.expect) || strings.Contains(clue, "inject") ||
			strings.Contains(clue, "caused") {
			t.Error(tc.expect, clue)
		}
	}
}

// The API tests exercise PostgreSQL, the shared MCP read and real state transitions.
func TestBriefConcurrentReadsDoNotMutateEvidence(t *testing.T) {
	v := measured()
	original, _ := json.Marshal(v)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			c := Build("sale", v, at).Comparison
			if c == nil || c.PriorMS != 1 || c.RecentMS != 2.5 {
				t.Errorf("wrong mean %+v", c)
			}
		})
	}
	wg.Wait()
	after, err := json.Marshal(v)
	if err != nil || string(original) != string(after) {
		t.Fatal("mutated review", err)
	}
}
