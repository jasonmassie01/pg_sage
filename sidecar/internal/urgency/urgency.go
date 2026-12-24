// Package urgency is the executable form of the urgency rules (chapter 05,
// section 6). Urgency comes from consequence and time, never from a ratio alone.
package urgency

import (
	"fmt"
	"strings"
	"time"
)

// Urgency is one of three words. The empty value means "not an issue".
type Urgency string

// Urgencies.
const (
	Now  Urgency = "now"  // "Act now": the only one that interrupts people
	Plan Urgency = "plan" // "Plan": always with a date or a horizon
	Tidy Urgency = "tidy" // "Tidy up": safe to ignore
	None Urgency = ""     // no issue; the why says what was seen
)

// Rank orders urgencies: none < tidy < plan < now.
func (u Urgency) Rank() int {
	switch u {
	case Now:
		return 3
	case Plan:
		return 2
	case Tidy:
		return 1
	}
	return 0
}

// Horizons used when no date is known.
const (
	ThisWeek  = "this week"
	ThisMonth = "this month"
)

// Our own settings, not research results. The second group repeats defaults of
// 2.7.0.
const (
	diskNow       = 48 * time.Hour
	diskPlan      = 60 * day
	counterNow    = 30 * day
	counterPlan   = 365 * day
	counterFull   = 0.85           // only when no growth is known
	counterNearly = 0.95           // however slowly it grows
	trendCounts   = 24 * time.Hour // a shorter trend can only raise the urgency
	diskLow       = 1 << 30        // 1 GB, whatever the growth
	indexPlan     = time.Hour      // database time saved per day
	crashNow      = 30 * time.Minute

	connWarn          = 0.80             // forecaster.connection_warn_pct
	LockWaitThreshold = time.Minute      // Actual wait, independent of polling cadence
	idleWarn          = 30 * time.Minute // analyzer idle_in_transaction timeout
	statsMinRows      = 10_000           // analyzer.analyze_stale_min_rows
	supportWindow     = 90 * day         // pgversion.EOLWindow
	freezeOverdue     = 2.0              // runway.OverdueCriticalRatio
	freezeAlarm       = 1_600_000_000    // Postgres: default of vacuum_failsafe_age
	day               = 24 * time.Hour
)

// Signal is one fact about a database, measured at one time.
type Signal struct {
	At   time.Time
	Fact Fact
}

// Fact is implemented by the fact types in this package.
type Fact interface {
	judge(at time.Time) result
}

type result struct {
	urgency Urgency
	by      *time.Time
	horizon string
	why     string
}

const cantTell = "Can't tell: "

// Of returns the urgency, a real deadline if one is known, else a horizon for
// Plan, and one plain sentence with the reason. The reason is never empty.
func Of(s Signal) (urgency Urgency, by *time.Time, horizon, why string) {
	if s.Fact == nil {
		return None, nil, "", cantTell + "this check has no result yet."
	}
	r := s.Fact.judge(s.At)
	return r.urgency, r.by, r.horizon, r.why
}

// CantTell reports whether the check could not decide. Such a check must show
// as "Can't tell" and never as green.
func CantTell(why string) bool { return strings.HasPrefix(why, cantTell) }

func none(why string) result     { return result{why: why} }
func unknown(what string) result { return result{why: cantTell + what} }
func now(why string) result      { return result{urgency: Now, why: why} }
func tidy(why string) result     { return result{urgency: Tidy, why: why} }

func plan(horizon, why string) result {
	return result{urgency: Plan, horizon: horizon, why: why}
}

func (r result) until(at time.Time) result {
	r.by, r.horizon = &at, ""
	return r
}

// atLeast raises a result to Plan. A Plan that has a date keeps it: a real date
// says more than a horizon and comes first in the list.
func (r result) atLeast(horizon, why string) result {
	if r.urgency.Rank() >= Plan.Rank() {
		return r
	}
	return plan(horizon, why)
}

// deadline judges a limit that is `left` hours away. hours may be huge.
func deadline(at time.Time, hours float64, nowIn, planIn time.Duration, why string) result {
	switch {
	case hours < nowIn.Hours():
		return now(why).until(after(at, hours))
	case hours < planIn.Hours():
		return plan("", why).until(after(at, hours))
	}
	return none(why)
}

func after(at time.Time, hours float64) time.Time {
	return at.Add(time.Duration(hours * float64(time.Hour)))
}

// inAbout words a time span without false precision.
func inAbout(hours float64) string {
	switch {
	case hours < 1:
		return "within the hour"
	case hours < 72:
		return fmt.Sprintf("in about %s", count(hours, "hour"))
	case hours < 24*730:
		return fmt.Sprintf("in about %s", count(hours/24, "day"))
	}
	return "in more than two years"
}

func count(n float64, unit string) string {
	if n < 1.5 {
		return "1 " + unit
	}
	return fmt.Sprintf("%.0f %ss", n, unit)
}
