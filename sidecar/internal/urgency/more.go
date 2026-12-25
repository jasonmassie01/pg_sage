package urgency

import "time"

// Upkeep is a problem that costs a little and breaks nothing: always Tidy up.
// It serves each condition of that urgency without a fact of its own. Why is
// its one sentence.
type Upkeep struct{ Why string }

func (u Upkeep) judge(time.Time) result {
	if u.Why == "" {
		return unknown("this check did not say what it found.")
	}
	return tidy(u.Why)
}

// GoalMissed is a goal of the owner that fails so often that the limit for the
// month is used up before the month ends.
type GoalMissed struct{}

func (GoalMissed) judge(time.Time) result {
	return now("This goal is missed too often to last the month.")
}

// Crashed is a crash of the server that the server log names. Last is the time
// of the newest line about it, zero when there is none: that is long ago.
type Crashed struct{ Last time.Time }

func (c Crashed) judge(at time.Time) result {
	if at.Sub(c.Last) < crashNow {
		return now("Postgres crashed and started again.")
	}
	return none("Postgres has not crashed in the last 30 minutes.")
}
