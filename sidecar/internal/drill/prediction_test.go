package drill

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
)

func recentRecoveries() []Result {
	var rows []Result
	for i, seconds := range []float64{9, 13, 11, 10, 12} {
		finish := recNow.AddDate(0, 0, -30*i)
		r := passedAt(finish, seconds)
		r.ID = int64(10 - i)
		r.DatabaseID = 15
		r.Provider, r.Kind = clone.CommandAdapter, clone.KindFullCopy
		r.RecoveryPoint = r.RequestedAt.Add(-5 * time.Minute)
		ready := r.RequestedAt.Add(time.Second)
		r.ReadyAt = &ready
		r.Invariants = []Invariant{
			{Name: "backup_age", Status: StatusPass},
			{Name: "database", Status: StatusPass},
		}
		rows = append(rows, *r)
	}
	return rows
}

func TestRecoveryEvidenceRollingPrediction(t *testing.T) {
	rows := recentRecoveries()
	// An earlier provider's results cannot move this forecast.
	rows = append(rows, *passedAt(recNow.AddDate(0, -6, 0), 1234))
	for range 8 {
		t.Run("read", func(t *testing.T) {
			t.Parallel()
			got := PredictRecovery(rows, recNow)
			if got == nil || got.Seconds != 11 || got.Samples != 5 ||
				!strings.Contains(got.Explanation, "11 s") ||
				!strings.Contains(got.Explanation, "restore") {
				t.Fatalf("forecast = %+v, want 11 seconds from five drills", got)
			}
			if !reflect.DeepEqual(rows[:5], recentRecoveries()) {
				t.Fatal("forecast modified caller's history")
			}
		})
	}
}

func TestRecoveryEvidencePredictionRequiresComparableHistory(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*Result)
	}{
		{"failure", func(r *Result) { r.Passed = false }},
		{"wrong_database", func(r *Result) { r.Database = "wrong" }},
		{"reregistered", func(r *Result) { r.DatabaseID++ }},
		{"different_provider", func(r *Result) { r.Provider = "dle" }},
		{"different_kind", func(r *Result) { r.Kind = clone.KindBranch }},
		{"missing", func(r *Result) { r.RTOSeconds = nil }},
		{"zero", func(r *Result) { r.RTOSeconds = rto(0) }},
		{"negative", func(r *Result) { r.RTOSeconds = rto(-1) }},
		{"invalid", func(r *Result) { r.RTOSeconds = rto(math.NaN()) }},
		{"infinite", func(r *Result) { r.RTOSeconds = rto(math.Inf(1)) }},
		{"overlap", func(r *Result) { r.FinishedAt = recNow }},
		{"bad_clock", func(r *Result) { r.RequestedAt = r.FinishedAt.Add(time.Hour) }},
		{"no_time", func(r *Result) { r.RequestedAt = time.Time{} }},
		{"no_point", func(r *Result) { r.RecoveryPoint = time.Time{} }},
		{"legacy", func(r *Result) { r.Invariants = nil }},
		{"unverified", func(r *Result) { r.Invariants[1].Status = StatusUnknown }},
		{"failed_check", func(r *Result) { r.Invariants[0].Status = StatusFail }},
		{"missing_id", func(r *Result) { r.ID = 0 }},
		{"duplicate", func(r *Result) { r.ID = 10 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			rows := recentRecoveries()
			test.edit(&rows[2])
			if got := PredictRecovery(rows, recNow); got != nil {
				t.Fatalf("unreliable history returned %+v", got)
			}
		})
	}
}

func TestRecoveryEvidencePredictionBoundaries(t *testing.T) {
	rows := recentRecoveries()
	for n := 0; n < 5; n++ {
		if got := PredictRecovery(rows[:n], recNow); got != nil {
			t.Fatalf("forecast with %d samples = %+v", n, got)
		}
	}
	if got := PredictRecovery(rows, recNow.Add(RecoverabilityWindow)); got == nil ||
		got.Seconds != 11 {
		t.Fatalf("lost the exact 35-day boundary: %+v", got)
	}
	for _, now := range []time.Time{time.Time{}, recNow.Add(-time.Second),
		recNow.Add(RecoverabilityWindow + time.Microsecond)} {
		if got := PredictRecovery(rows, now); got != nil {
			t.Fatalf("forecast at %v = %+v", now, got)
		}
	}
}
