package cases

import (
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/words"
)

// differsSuffix ends the next step of a head whose content the case no
// longer proposes, so it never reads as the current proposal's history.
const differsSuffix = "; the current proposal differs"

// recommendationNextStep says, in one line, what happened to the head and
// what pg_sage does next. differs is set when the case proposes content
// other than the head's.
func recommendationNextStep(r CaseRecommendation, differs bool, now time.Time) string {
	state := recommendation.State(r.State)
	if !state.Valid() {
		return fmt.Sprintf("Recommendation state unknown (%s); review it before acting", r.State)
	}
	if !differs {
		return stateStep(state, r, now)
	}
	if step, ok := earlierContentStep(state, r, now); ok {
		return step
	}
	return stateStep(state, r, now) + differsSuffix
}

// stateStep is the next step of a head in a known state.
func stateStep(state recommendation.State, r CaseRecommendation, now time.Time) string {
	switch state {
	case recommendation.StateReverted:
		return fmt.Sprintf("pg_sage applied this%s and reverted it: %s",
			onDate(r.AppliedAt, now), reasonOrNone(r.Reason))
	case recommendation.StateAbandoned:
		return "Stopped after " + words.CountOf(r.AttemptCount, "failed attempt", "failed attempts")
	case recommendation.StateFailed:
		return failedStep(r.NextAttemptAt, now)
	case recommendation.StateSuperseded:
		return "Superseded: the analyzer no longer proposes this change"
	case recommendation.StateVerified:
		return fmt.Sprintf("pg_sage applied this%s and verified it", onDate(r.AppliedAt, now))
	case recommendation.StateInconclusive:
		return fmt.Sprintf("pg_sage applied this%s; verification was inconclusive",
			onDate(r.AppliedAt, now))
	case recommendation.StateApplied:
		return fmt.Sprintf("pg_sage applied this%s; verification has not started",
			onDate(r.AppliedAt, now))
	case recommendation.StateVerifying:
		return fmt.Sprintf("pg_sage applied this%s; verification is in progress",
			onDate(r.AppliedAt, now))
	case recommendation.StateApplying:
		return "pg_sage is applying this now"
	case recommendation.StateApproved:
		return "Approved; waiting for the executor"
	default:
		return "Proposed; awaiting approval"
	}
}

// earlierContentStep describes a refused or failed head whose content the
// case no longer proposes.
func earlierContentStep(state recommendation.State, r CaseRecommendation, now time.Time) (string, bool) {
	switch state {
	case recommendation.StateReverted:
		return fmt.Sprintf("pg_sage reverted an earlier version%s: %s%s",
			onDate(&r.UpdatedAt, now), reasonOrNone(r.Reason), differsSuffix), true
	case recommendation.StateAbandoned:
		return "An earlier version stopped after " +
			words.CountOf(r.AttemptCount, "failed attempt", "failed attempts") + differsSuffix, true
	case recommendation.StateFailed:
		return "An earlier version failed" + differsSuffix, true
	default:
		return "", false
	}
}

func failedStep(next *time.Time, now time.Time) string {
	if !retryPending(next, now) {
		return "The last attempt failed; a retry is due"
	}
	zone := now.Location()
	if zone == time.Local {
		zone = time.UTC
	}
	return "Retrying after " + words.Clock(*next, now, zone.String()) + " " + next.In(zone).Format("MST")
}

func onDate(t *time.Time, now time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return " on " + words.Day(*t, now.Location().String())
}

func reasonOrNone(reason string) string {
	if reason == "" {
		return "no reason was recorded"
	}
	return reason
}
