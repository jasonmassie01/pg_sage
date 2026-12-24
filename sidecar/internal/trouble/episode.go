package trouble

import "time"

// Episode uses a logical resource across changes of session PID.
type Episode struct {
	Database, Kind, Object string
	Last, CleanSince       time.Time
	Closed                 bool
}

type Observation uint8

const (
	Unknown Observation = iota
	Clean
	Present
)

func Match(open, next Episode) bool {
	return !open.Closed && open.Database == next.Database && open.Kind == next.Kind &&
		open.Object == next.Object && next.Last.Sub(open.Last) <= 10*time.Minute
}

func Advance(e Episode, o Observation, at time.Time) Episode {
	if e.Closed || at.Before(e.Last) {
		return e
	}
	switch o {
	case Present:
		e.Last = at
		e.CleanSince = time.Time{}
	case Clean:
		if e.CleanSince.IsZero() {
			e.CleanSince = at
		}
		e.Closed = at.Sub(e.CleanSince) >= time.Minute
	default:
		e.CleanSince = time.Time{}
	}
	return e
}
