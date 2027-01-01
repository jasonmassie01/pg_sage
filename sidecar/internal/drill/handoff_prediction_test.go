package drill

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func handoffs() []Result {
	rows := recentRecoveries()
	for i, ms := range []int{525, 490, 570, 500, 480} {
		row := &rows[i]
		ready := row.RequestedAt.Add(time.Duration(ms) * time.Millisecond)
		row.ReadyAt = &ready
		row.Invariants = append(row.Invariants, Invariant{
			Name: "readable", Table: "public.orders", Status: StatusPass,
		})
	}
	return rows
}

func TestRecoveryEvidenceReadinessAndVerification(t *testing.T) {
	rows := handoffs()
	for range 4 {
		t.Run("forecast", func(t *testing.T) {
			t.Parallel()
			got := PredictRecovery(rows, recNow)
			if got == nil || got.Seconds != 0.5 || got.Samples != 5 {
				t.Fatalf("wanted median handoff 0.5 seconds, got %+v", got)
			}
			for _, word := range []string{"0.5 s", "11 s", "copy", "checks", "five"} {
				if !strings.Contains(got.Explanation, word) {
					t.Errorf("missing %q: %s", word, got.Explanation)
				}
			}
			if !reflect.DeepEqual(rows, handoffs()) {
				t.Fatal("forecast modified the RTO or its history")
			}
		})
	}
}

func TestRecoveryEvidenceReadinessNeedsFiveComparableCopies(t *testing.T) {
	for name, change := range map[string]func(*Result){
		"missing read": func(r *Result) { r.Invariants = r.Invariants[:2] },
		"no table":     func(r *Result) { r.Invariants[2].Table = "  " },
		"no duration":  func(r *Result) { at := r.RequestedAt; r.ReadyAt = &at },
	} {
		t.Run(name, func(t *testing.T) {
			rows := handoffs()
			change(&rows[2])
			got := PredictRecovery(rows, recNow)
			if got == nil || got.Seconds != 11 || strings.Contains(got.Explanation, "0.5 s") {
				t.Fatalf("mixed clocks in the same forecast: %+v", got)
			}
		})
	}
}

func TestRecoveryEvidenceRejectedHandoff(t *testing.T) {
	for name, change := range map[string]func(*Result){
		"no handoff":     func(r *Result) { r.ReadyAt = nil },
		"defect":         func(r *Result) { r.Invariants[2].Status = StatusFail },
		"provider error": func(r *Result) { r.Failure = "copy interrupted" },
		"failed":         func(r *Result) { r.Passed = false },
		"out of order":   func(r *Result) { at := r.FinishedAt.Add(time.Second); r.ReadyAt = &at },
		"wrong copy":     func(r *Result) { r.DatabaseID++ },
	} {
		t.Run(name, func(t *testing.T) {
			rows := handoffs()
			change(&rows[1])
			if got := PredictRecovery(rows, recNow); got != nil {
				t.Fatalf("unverified copy: %+v", got)
			}
		})
	}
	if got := PredictRecovery(nil, recNow); got != nil {
		t.Fatalf("empty history: %+v", got)
	}
}
