package drill

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
)

// RecoverySamples is the number of consecutive comparable drills in a forecast.
const RecoverySamples = 5

// RecoveryEstimate describes a similar future restore, not a recovery objective.
type RecoveryEstimate struct {
	Seconds     float64 `json:"seconds"`
	Samples     int     `json:"samples"`
	Explanation string  `json:"explanation"`
}

// PredictRecovery uses the most recent five completed physical restores. Never search
// past a failed or incomparable drill for a better history. Rows are newest first.
func PredictRecovery(history []Result, now time.Time) *RecoveryEstimate {
	if len(history) < RecoverySamples || now.IsZero() || history[0].Database == "" {
		return nil
	}
	var times [RecoverySamples]float64
	until := now
	for i, row := range history[:RecoverySamples] {
		if !comparableRestore(history[0], row) || row.FinishedAt.After(until) ||
			until.Sub(row.FinishedAt) > RecoverabilityWindow ||
			i > 0 && row.ID >= history[i-1].ID {
			return nil
		}
		times[i] = *row.RTOSeconds
		until = row.RequestedAt
	}
	verified := *median(times[:])
	label := forecastLabel(verified)
	if ready, ok := medianHandoff(history[:RecoverySamples]); ok {
		return &RecoveryEstimate{Seconds: ready, Samples: RecoverySamples,
			Explanation: "In five recent restore drills the copy became available after about " +
				forecastLabel(ready) + ". Including checks, allow about " + label +
				" in total. Wait for the checks before using the copy."}
	}
	return &RecoveryEstimate{Seconds: verified, Samples: RecoverySamples,
		Explanation: "For a similar backup, allow about " + label +
			" for a restore based on five recent drills."}
}

func forecastLabel(seconds float64) string {
	if seconds < 10 {
		return fmt.Sprintf("%.3g s", seconds)
	}
	return displaySeconds(seconds)
}

// medianHandoff is for already validated, comparable restores. ReadyAt measures
// when the provider handed over the copy. RTO also includes the subsequent
// checks. Keep that full time for older histories without verified table reads,
// and never take a median over a mixture of the two clocks.
func medianHandoff(rows []Result) (float64, bool) {
	var times [RecoverySamples]float64
	for i, r := range rows {
		seconds := r.ReadyAt.Sub(r.RequestedAt).Seconds()
		if seconds <= 0 || !slices.ContainsFunc(r.Invariants, passedTableRead) {
			return 0, false
		}
		times[i] = seconds
	}
	return *median(times[:]), true
}

func passedTableRead(check Invariant) bool {
	return check.Name == "readable" && check.Status == StatusPass &&
		strings.TrimSpace(check.Table) != ""
}

func comparableRestore(first, r Result) bool {
	if !r.Passed || r.Failure != "" || r.ID <= 0 || r.Database != first.Database ||
		r.DatabaseID != first.DatabaseID || !sameSeries(first, r) ||
		r.Provider != clone.CommandAdapter ||
		r.Kind != clone.KindFullCopy || r.RTOSeconds == nil || !allPassed(r.Invariants) {
		return false
	}
	if r.RequestedAt.IsZero() || r.ReadyAt == nil || r.ReadyAt.Before(r.RequestedAt) ||
		r.FinishedAt.Before(*r.ReadyAt) || r.RecoveryPoint.IsZero() ||
		r.RecoveryPoint.After(*r.ReadyAt) {
		return false
	}
	t := *r.RTOSeconds
	if t <= 0 || math.IsNaN(t) || math.IsInf(t, 0) ||
		t < r.ReadyAt.Sub(r.RequestedAt).Seconds()-1e-6 ||
		t > r.FinishedAt.Sub(r.RequestedAt).Seconds()+1e-6 {
		return false
	}
	var physical, recent bool
	for _, check := range r.Invariants {
		switch check.Name {
		case "database":
			physical = check.Status == StatusPass
		case "backup_age":
			recent = check.Status == StatusPass
		}
	}
	return physical && recent
}
