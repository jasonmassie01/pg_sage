package trouble

import "time"

// A statement age is not a SyncRep wait duration. Require consecutive
// observations of the same session and statement through the full minute.
type CopyWaiter struct {
	PID            int
	Started, Query time.Time
}

type CopyWatch struct{ first map[CopyWaiter]time.Time }

func (w *CopyWatch) Observe(now time.Time, rows []CopyWaiter, known bool) bool {
	if !known || now.IsZero() {
		w.first = nil
		return false
	}
	next := make(map[CopyWaiter]time.Time, len(rows))
	defer func() { w.first = next }()
	for _, r := range rows {
		if r.PID <= 0 || r.Started.IsZero() || r.Query.IsZero() || r.Query.Before(r.Started) {
			continue
		}
		start, ok := w.first[r]
		if !ok || now.Before(start) {
			start = now
		}
		next[r] = start
	}
	for _, start := range next {
		if now.Sub(start) >= time.Minute {
			return true
		}
	}
	return false
}
