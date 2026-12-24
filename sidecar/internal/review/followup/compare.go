package followup

import (
	"math"
	"slices"
	"strconv"
)

func (c counter) calls() int64   { return c.lastCalls - c.firstCalls }
func (c counter) total() float64 { return c.lastMS - c.firstMS }

// Reject resets between cuts even if each interval looks internally sound.
func (c counter) follows(old counter) bool {
	return !c.broken && !old.broken && c.epoch != nil && old.epoch != nil &&
		c.epoch.Equal(*old.epoch) && c.firstCalls >= old.lastCalls && c.firstMS >= old.lastMS &&
		(c.firstCalls != old.lastCalls || c.firstMS == old.lastMS)
}

// An intervening sample can expose eviction even after both counters
// regrow past the pre-change baseline. Missing activity alone proves no
// reset. Only invalidate the affected ID in the recovery period.
func guardRecovery(before, during, after period) {
	for id, last := range after {
		if middle, ok := during[id]; ok && (!last.follows(middle) || !middle.follows(before[id])) {
			last.broken = true
			after[id] = last
		}
	}
}

func (w *Window) compare(target int64, before, after period) {
	p := &Peers{}
	w.Peers = p
	ids := []int64{target}
	for id := range before {
		if id != target {
			ids = append(ids, id)
		}
	}
	for id := range after {
		if _, exists := before[id]; !exists && id != target {
			ids = append(ids, id)
		}
	}
	// Stable summation order and signed ID tie-breaker.
	slices.Sort(ids)
	p.Observed = len(ids) - 1
	for _, id := range ids {
		shift, delta, gap := match(id, before, after)
		if id == target {
			w.Target, w.TargetGap = shift, gap
		} else if shift != nil {
			p.add(id, shift, delta)
		}
	}
	switch {
	case p.Matched == 0 && w.Target == nil:
		w.State = "unavailable"
		w.Detail = "No comparable queries. Check query-store coverage and reset times."
	case w.Target == nil || p.Matched == 0 || p.Matched != p.Observed:
		w.State = "partial"
		w.Detail = "Some comparisons lack stable samples. Check unmatched traffic separately."
	default:
		w.State = "measured"
		w.Detail = "These samples show timing changes. Check workload mix and writes separately."
	}
}

func match(id int64, before, after period) (*Shift, float64, string) {
	b, hasBefore := before[id]
	a, hasAfter := after[id]
	switch {
	case !hasBefore || !hasAfter:
		return nil, 0, "Missing query samples in one or both intervals."
	case !a.follows(b):
		return nil, 0, "Check for a reset, missing statistics epoch or inconsistent counters."
	case b.gaps || a.gaps:
		return nil, 0, "Samples leave a gap over three minutes or miss an interval edge."
	case b.samples < 15 || a.samples < 15 || b.calls() < 30 || a.calls() < 30:
		return nil, 0, "Each interval needs 30 calls across at least 15 active minutes."
	}
	s := &Shift{
		BeforeMS: b.total() / float64(b.calls()), AfterMS: a.total() / float64(a.calls()),
		BeforeCalls: strconv.FormatInt(b.calls(), 10), AfterCalls: strconv.FormatInt(a.calls(), 10),
		BeforeSamples: b.samples, AfterSamples: a.samples,
	}
	delta := a.total() - s.BeforeMS*float64(a.calls())
	// Reserve enough range for summing every matched peer without overflow.
	if !(math.Abs(delta) <= math.MaxFloat64/maxGroups) {
		return nil, 0, "Execution times exceed the supported range."
	}
	if s.BeforeMS == s.AfterMS {
		delta = 0
	}
	if s.BeforeMS > 0 {
		pct := (s.AfterMS - s.BeforeMS) / s.BeforeMS * 100
		if math.Abs(pct) <= math.MaxFloat64 {
			s.ChangePct = &pct
		}
	}
	return s, delta, ""
}

func (p *Peers) add(id int64, s *Shift, delta float64) {
	p.Matched++
	p.TimeChangeMS += delta
	if s.AfterMS <= s.BeforeMS {
		return
	}
	p.Slower++
	p.SlowerMS += delta
	if s.BeforeMS <= 0 || s.AfterMS < 2*s.BeforeMS {
		return
	}
	best := p.Slowest
	if best != nil {
		if delta < best.TimeChangeMS {
			return
		}
		if delta == best.TimeChangeMS && s.AfterMS/s.BeforeMS <= best.AfterMS/best.BeforeMS {
			return
		}
	}
	p.Slowest = &Peer{QueryID: strconv.FormatInt(id, 10),
		BeforeMS: s.BeforeMS, AfterMS: s.AfterMS, BeforeCalls: s.BeforeCalls,
		AfterCalls: s.AfterCalls, TimeChangeMS: delta}
}
