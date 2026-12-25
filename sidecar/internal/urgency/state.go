package urgency

import (
	"fmt"
	"time"
)

// Unreachable: pg_sage cannot connect to the database.
type Unreachable struct{ Since time.Time }

func (Unreachable) judge(time.Time) result {
	return now("pg_sage cannot reach the database, so your app may be down.")
}

// Backup is what is known about backups.
type Backup struct {
	LastGood time.Time     // zero: no backup is known
	MaxAge   time.Duration // the oldest a backup may be
	Failing  bool          // the newest attempt failed
}

func (b Backup) judge(at time.Time) result {
	switch {
	case b.LastGood.IsZero():
		return plan(ThisWeek, "Nobody has shown pg_sage a backup of this database.")
	case b.Failing:
		return plan(ThisWeek, "The newest backup failed.")
	case b.MaxAge <= 0:
		return unknown("pg_sage does not know how old a backup may be.")
	case at.Sub(b.LastGood) > b.MaxAge:
		return plan(ThisWeek, "The last good backup is older than it should be.")
	}
	return none("The last good backup is recent.")
}

// Connections counts sessions against the limit that applies: the server's,
// or a lower one of the database or the user.
type Connections struct {
	Used, Max int
	Refused   int // connections turned away since the last check
}

func (c Connections) judge(time.Time) result {
	switch {
	case c.Refused > 0:
		return now("New connections are being turned away.")
	case c.Max <= 0:
		return unknown("pg_sage could not read how many connections are allowed.")
	case c.Used >= c.Max:
		return now("Every connection is in use, so new ones are turned away.")
	case float64(c.Used) >= connWarn*float64(c.Max):
		return plan(ThisWeek, fmt.Sprintf("%d of %d connections are in use.", c.Used, c.Max))
	}
	return none(fmt.Sprintf("%d of %d connections are in use.", c.Used, c.Max))
}

// LockWait is a pile-up of sessions behind one holder.
type LockWait struct {
	Waiters int
	Longest time.Duration
}

func (l LockWait) judge(time.Time) result {
	if l.Waiters > 0 && l.Longest >= LockWaitThreshold {
		return now(fmt.Sprintf("One session has made %s wait for %s.",
			count(float64(l.Waiters), "other"), count(l.Longest.Minutes(), "minute")))
	}
	return none("No session has waited for long.")
}

// IdleWork is a session that started a change, went quiet and blocks nobody.
type IdleWork struct{ Idle time.Duration }

func (i IdleWork) judge(time.Time) result {
	if i.Idle >= idleWarn {
		return plan(ThisWeek, "A session left its work open. It can block other work and stop cleanup.")
	}
	return none("No session has left its work open for long.")
}

// MissingStatistics is a table for which Postgres stores no statistics. Has
// comes from the stored statistics, never from counters that a reset clears.
type MissingStatistics struct {
	Rows int64
	Has  bool
}

func (m MissingStatistics) judge(time.Time) result {
	switch {
	case m.Has:
		return none("Postgres knows what is in this table.")
	case m.Rows < 0:
		return unknown("pg_sage could not read how many rows this table has.")
	case m.Rows < statsMinRows:
		return none("This table is small, so guesses do no harm.")
	}
	return plan(ThisWeek, "Postgres knows nothing about this table, so it guesses.")
}

// CleanupOff is automatic cleanup that somebody switched off.
type CleanupOff struct{ WholeServer bool }

func (c CleanupOff) judge(time.Time) result {
	if c.WholeServer {
		return plan(ThisWeek, "Postgres cleans up nothing by itself on this server.")
	}
	return plan(ThisWeek, "Postgres does not clean up this table by itself.")
}

// UnsafeWrites is fsync = off: a power cut can destroy the database.
type UnsafeWrites struct{}

func (UnsafeWrites) judge(time.Time) result {
	return now("A power cut or crash can destroy this database.")
}

// Exposed is data that people can read who should not.
type Exposed struct{ ToStrangers bool }

func (e Exposed) judge(time.Time) result {
	if e.ToStrangers {
		return now("Strangers can read this data.")
	}
	return plan(ThisWeek, "More people than needed can read this data.")
}

// DuplicateIndex is a second copy of an index, whatever its size.
type DuplicateIndex struct{ Bytes int64 }

func (DuplicateIndex) judge(time.Time) result {
	return tidy("Each write updates two copies. Nothing breaks if you leave it.")
}

// MissingIndex covers an unindexed foreign key and a query that reads too
// much. SavedPerDay is database time saved per day; it sets the order, and over
// an hour it makes the index worth a plan.
type MissingIndex struct{ SavedPerDay time.Duration }

func (m MissingIndex) judge(time.Time) result {
	if m.SavedPerDay <= 0 {
		return none("An index here would save no time.")
	}
	if m.SavedPerDay < time.Minute {
		return tidy("An index here would save less than a minute a day.")
	}
	if m.SavedPerDay > indexPlan {
		return plan(ThisMonth, saves(m.SavedPerDay))
	}
	return tidy(saves(m.SavedPerDay))
}

func saves(perDay time.Duration) string {
	about := count(perDay.Minutes(), "minute")
	if perDay >= 2*time.Hour {
		about = count(perDay.Hours(), "hour")
	}
	return "An index here would save about " + about + " a day."
}

// Ratio is a percentage with no known effect: cache hits, planning time,
// share of one processor, a full statistics table, growth in calls.
type Ratio struct {
	Name    string
	Percent float64
}

func (Ratio) judge(time.Time) result {
	return none("This number alone does not show that anyone is affected.")
}
