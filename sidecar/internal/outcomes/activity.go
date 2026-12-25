package outcomes

import (
	"sort"
	"time"
)

// ActivityQuery reads the latest change to each action. After is exclusive
// and takes precedence over Since. Omit both for the last 24 hours.
type ActivityQuery struct {
	Now, After time.Time
	Since      time.Duration
	Limit      int
}

// ActivityRow adds visit-independent recovery state and exact identifiers.
// RollbackCandidate remains false unless the API confirms an eligible caller.
type ActivityRow struct {
	Row
	// Activity fills the embedded row's exact ID strings at every size.
	ActivityAt        time.Time      `json:"activity_at"`
	ActivityKind      string         `json:"activity_kind"`
	DecidedAt         *time.Time     `json:"decided_at,omitempty"`
	RecoveredAt       *time.Time     `json:"recovered_at,omitempty"`
	Outstanding       bool           `json:"outstanding"`
	Reason            string         `json:"reason"`
	RollbackCandidate bool           `json:"rollback_candidate"`
	Measurement       *Measurement   `json:"measurement,omitempty"`
	Watch             *ActivityWatch `json:"watch,omitempty"`
}

// ActivityCoverage.Through is a conservative acknowledgement cursor. It
// can precede some of the displayed events. Never advance it on partial reads.
type ActivityCoverage struct {
	From      time.Time `json:"from"`
	Through   time.Time `json:"through"`
	Requested int       `json:"requested"`
	Read      int       `json:"read"`
	Missed    bool      `json:"missed"`
}

// ActivityResult is a feed, not a second source of execution counts.
type ActivityResult struct {
	Since                string           `json:"since"`
	Rows                 []ActivityRow    `json:"rows"`
	Outstanding          []ActivityRow    `json:"outstanding"`
	Truncated            bool             `json:"truncated"`
	OutstandingTruncated bool             `json:"outstanding_truncated"`
	Partial              bool             `json:"partial"`
	Errors               []ReadError      `json:"errors"`
	Coverage             ActivityCoverage `json:"coverage"`
	limit                int
}

func (q ActivityQuery) defaults() ActivityQuery {
	if q.Now.IsZero() {
		q.Now = time.Now()
	}
	if q.Since <= 0 {
		q.Since = DefaultSince
	}
	if q.Limit <= 0 {
		q.Limit = DefaultLimit
	}
	q.Limit = min(q.Limit, MaxLimit)
	return q
}

// NewActivity starts a bounded fleet read. No sources is incomplete.
func NewActivity(q ActivityQuery) ActivityResult {
	q = q.defaults()
	r := ActivityResult{
		Rows: []ActivityRow{}, Outstanding: []ActivityRow{}, Errors: []ReadError{},
		limit: q.Limit, Partial: true,
	}
	c := &r.Coverage
	c.From = q.After.UTC()
	if q.After.IsZero() || q.After.After(q.Now) {
		c.Missed = !q.After.IsZero()
		c.From = q.Now.UTC().Add(-q.Since)
		r.Since = FormatSince(q.Since)
	}
	if floor := q.Now.UTC().Add(-MaxSince); c.From.Before(floor) {
		c.From, c.Missed = floor, true
	}
	return r
}

// Unread counts every absent source, but bounds the list of example errors.
func (r *ActivityResult) Unread(database, why string) {
	r.Coverage.Requested++
	r.Partial = true
	if len(r.Errors) < 50 {
		r.Errors = append(r.Errors, ReadError{Database: database, Error: why})
	}
}

// Add merges one successful read. Cap both streams after each source so
// fleet size does not multiply the retained page size.
func (r *ActivityResult) Add(p ActivityResult) {
	c := &r.Coverage
	c.Requested++
	c.Read++
	if c.Through.IsZero() || p.Coverage.Through.Before(c.Through) {
		c.Through = p.Coverage.Through
	}
	c.Missed = c.Missed || p.Coverage.Missed
	r.Rows, r.Truncated = activityPage(append(r.Rows, p.Rows...), r.limit,
		r.Truncated || p.Truncated)
	r.Outstanding, r.OutstandingTruncated = activityPage(
		append(r.Outstanding, p.Outstanding...), r.limit,
		r.OutstandingTruncated || p.OutstandingTruncated)
	r.Partial = c.Missed || c.Read != c.Requested || r.Truncated || r.OutstandingTruncated
}

func activityPage(rows []ActivityRow, limit int, cut bool) ([]ActivityRow, bool) {
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if !a.ActivityAt.Equal(b.ActivityAt) {
			return a.ActivityAt.After(b.ActivityAt)
		}
		if a.Database != b.Database {
			return a.Database < b.Database
		}
		return a.ActionID > b.ActionID
	})
	if len(rows) > limit {
		clear(rows[limit:])
		return rows[:limit], true
	}
	return rows, cut
}
