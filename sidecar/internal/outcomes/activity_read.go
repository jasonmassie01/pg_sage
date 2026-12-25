package outcomes

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const activityOverlap = 5 * time.Second

func activityThrough(now, source time.Time, writer *time.Time) time.Time {
	if source.Before(now) {
		now = source
	}
	if writer != nil && writer.Before(now) {
		now = *writer
	}
	return now.UTC().Add(-activityOverlap).Truncate(time.Microsecond)
}

type activityClock struct {
	Source time.Time
	Writer *time.Time
	Unsure bool
}

func (r *ActivityResult) watermark(ctx context.Context, db Querier, now time.Time) error {
	started := time.Now()
	rows, err := db.Query(ctx, activityClockSQL)
	if err != nil {
		return err
	}
	info, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[activityClock])
	if err != nil {
		return err
	}
	c := &r.Coverage
	c.Through = activityThrough(now, info.Source, info.Writer)
	c.Missed = c.Missed || info.Unsure || info.Source.Before(started.Add(-activityOverlap)) ||
		info.Source.After(time.Now().Add(activityOverlap)) ||
		(info.Writer != nil && !info.Writer.After(c.From))
	return nil
}

// ReadActivity is a read-only snapshot of events and unresolved harm on
// one database. A failure returns no rows, even if the stream failed late.
func ReadActivity(ctx context.Context, db Querier, database string,
	q ActivityQuery) (ActivityResult, error) {
	if db == nil {
		return ActivityResult{}, fmt.Errorf("read activity: %s: no database", database)
	}
	q = q.defaults()
	r := NewActivity(q)
	if err := r.watermark(ctx, db, q.Now); err != nil {
		return ActivityResult{}, fmt.Errorf("read activity clock: %s: %w", database, err)
	}
	from := r.Coverage.From.Truncate(time.Microsecond)
	rows, err := db.Query(ctx, activitySQL, from, q.After.IsZero(), r.limit+1)
	if err != nil {
		return ActivityResult{}, fmt.Errorf("read activity: %s: %w", database, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := r.collect(rows, database, q.Now); err != nil {
			return ActivityResult{}, fmt.Errorf("scan activity: %s: %w", database, err)
		}
	}
	if err := rows.Err(); err != nil {
		return ActivityResult{}, fmt.Errorf("stream activity: %s: %w", database, err)
	}
	r.Coverage.Read, r.Coverage.Requested = 1, 1
	r.Partial = r.Coverage.Missed || r.Truncated || r.OutstandingTruncated
	return r, nil
}

type activityScan struct {
	scanned
	recoveryAt *time.Time
	recovery   string
	latest     string
	regressed  bool
	proof      activityProof
}

func (r *ActivityResult) collect(rows pgx.Rows, database string, now time.Time) error {
	var a ActivityRow
	var s activityScan
	var recent, harm, missed bool
	targets := append(s.targets(&a.Row), &a.ActivityAt, &a.DecidedAt, &s.recoveryAt, &s.recovery,
		&s.latest, &s.regressed, &a.Outstanding, &missed, &recent, &harm)
	targets = append(targets, s.proof.targets()...)
	if err := rows.Scan(targets...); err != nil {
		return err
	}
	r.Coverage.Missed = r.Coverage.Missed || missed
	s.fill(&a, database)
	s.evidence(&a, now)
	if recent {
		if len(r.Rows) < r.limit {
			r.Rows = append(r.Rows, a)
		} else {
			r.Truncated = true
		}
	}
	if harm {
		if len(r.Outstanding) < r.limit {
			r.Outstanding = append(r.Outstanding, a)
		} else {
			r.OutstandingTruncated = true
		}
	}
	return nil
}

func (s *activityScan) fill(a *ActivityRow, database string) {
	a.Row = build(a.Row, s.scanned, database)
	a.ActionIDText = strconv.FormatInt(a.ActionID, 10)
	if a.PlanID != nil {
		a.PlanIDText = strconv.FormatInt(*a.PlanID, 10)
	}
	if a.FindingID != nil {
		a.FindingIDText = strconv.FormatInt(*a.FindingID, 10)
	}
	s.setActivity(a)
	s.setDecision(a)
	s.setStatus(a)
	a.boundEffects()
}

func (s *activityScan) setActivity(a *ActivityRow) {
	a.ActivityAt, a.ActivityKind = a.ActivityAt.UTC(), "executed"
	if a.DecidedAt != nil {
		*a.DecidedAt = a.DecidedAt.UTC()
		if a.DecidedAt.Equal(a.ActivityAt) {
			a.ActivityKind = "verdict"
		}
	}
	if s.recovery != "" {
		a.RollbackState = s.recovery
		if s.recoveryAt != nil {
			*s.recoveryAt = s.recoveryAt.UTC()
			if s.recoveryAt.Equal(a.ActivityAt) {
				a.ActivityKind = "recovery"
			}
			if s.recovery == RollbackRolledBack {
				a.RecoveredAt = s.recoveryAt
			}
		}
	}
}

// A later plan judgment can disagree with the generic verifier. Do not
// display an old measurement under a different verdict or target metric.
func (s *activityScan) setDecision(a *ActivityRow) {
	switch {
	case s.regressed:
		a.Verdict = VerdictRegressed
	case s.latest != "":
		a.Verdict = s.latest
	case s.outcome == "unverifiable" && a.Verdict == VerdictPending:
		a.Verdict = VerdictUnverifiable
	}
	differentMetric := s.latest != "" && a.Measured != nil && s.step.metric != a.Measured.Metric
	if differentMetric || a.Verdict != verdictOf(s.outcomeVerdict, "", "") {
		a.Measured, a.MeasuredReason = nil, unmeasuredReason(a.Verdict, "")
		if measuredVerdict(a.Verdict) {
			a.MeasuredReason = "No matching measurement for this verdict."
		}
	}
}

func (s *activityScan) setStatus(a *ActivityRow) {
	if a.RollbackState == "rollback_skipped" && s.rollbackSQL == "" {
		a.RollbackState = RollbackNotReversible
	}
	a.Reason = a.reason()
	if s.recovery == "interrupted" {
		a.RollbackState = RollbackInProgress
		a.Reason = "Recovery is unconfirmed. An operator must inspect the interrupted attempt."
	}
	if a.Outstanding && s.recovery == RollbackRolledBack {
		a.RollbackState = RollbackInProgress
		a.Reason = "The plan reports a reversal without a matching recovery receipt."
	}
}

func (a ActivityRow) reason() string {
	switch a.RollbackState {
	case RollbackRolledBack:
		return "The change was reversed."
	case RollbackFailed:
		return "Rollback failed. Recovery needs review."
	case RollbackInProgress:
		return "Rollback started. Recovery is still unconfirmed."
	case "rollback_skipped":
		return "Rollback was skipped. Check the affected object and recovery options."
	case "rollback_withheld":
		return "Rollback was withheld. Check the recovery proposal."
	}
	if !a.Outstanding {
		return ""
	}
	if a.RollbackState == RollbackNotReversible {
		return "This change has no direct rollback. Recovery needs review."
	}
	return "A regression was measured. No reversal has been confirmed."
}

// A corrupt or oversized observation must not make the entire feed
// impossible to encode. Omit unsupported effects instead of inventing zeros.
func (a *ActivityRow) boundEffects() {
	for _, effect := range []**Effect{&a.Expected, &a.Measured} {
		if e := *effect; e != nil && (len(e.Metric) > 128 || len(e.Source) > 128 ||
			math.IsInf(e.ChangePct, 0) || math.IsNaN(e.ChangePct)) {
			*effect = nil
		}
	}
	if a.Measured == nil && a.MeasuredReason == "" {
		a.MeasuredReason = "No usable measurement was recorded."
	}
	if a.SavedHours != nil && (math.IsInf(*a.SavedHours, 0) || math.IsNaN(*a.SavedHours)) {
		a.SavedHours = nil
	}
}
