package rca

import (
	"fmt"
	"slices"
	"time"

	"github.com/pg-sage/sidecar/internal/signalid"
	"github.com/pg-sage/sidecar/internal/trouble"
)

// Distinct blocked tables belong to distinct incidents. A backend change on
// the same table refreshes that incident and invalidates its old proposal.
func lockGroups(sig *Signal) []Incident {
	if len(sig.blockers) == 0 {
		return []Incident{lockContentionIncident(sig)}
	}
	byTable := map[string][]BlockerIdentity{}
	var keys []string
	for _, b := range sig.blockers {
		if _, ok := byTable[b.LockedRelation]; !ok {
			keys = append(keys, b.LockedRelation)
		}
		byTable[b.LockedRelation] = append(byTable[b.LockedRelation], b)
	}
	slices.Sort(keys)
	out := make([]Incident, 0, len(keys))
	for _, name := range keys {
		s := *sig
		s.blockers = byTable[name]
		var blocked int
		for _, b := range s.blockers {
			blocked += b.TotalBlocked
		}
		s.Metrics = map[string]any{"lock_chain_count": len(s.blockers), "total_blocked": blocked}
		inc := lockContentionIncident(&s)
		if name != "" {
			inc.AffectedObjects = []string{name}
			inc.RootCause += " on " + name
		}
		if b := s.blockers[0]; b.QueuedDDLPID > 0 {
			inc.RootCause = fmt.Sprintf("A waiting change in process %d holds up %d sessions",
				b.QueuedDDLPID, b.QueuedDDLWaiters)
			if name != "" {
				inc.RootCause += " on " + name
			}
		}
		out = append(out, inc)
	}
	return out
}

func lockEpisode(inc *Incident) trouble.Episode {
	e := trouble.Episode{Database: inc.DatabaseName, Kind: "stuck", Last: lastSeen(inc)}
	if len(inc.AffectedObjects) > 0 {
		e.Object = inc.AffectedObjects[0]
	}
	return e
}

func issueGap(existing, next *Incident, window time.Duration) bool {
	if containsSignal(next.SignalIDs, signalid.LockContention) {
		for _, link := range next.CausalChain {
			if b := link.Blocker; b != nil && !b.WaitSince.IsZero() {
				return !trouble.Match(lockEpisode(existing), lockEpisode(next))
			}
		}
	}
	return next.DetectedAt.Sub(lastSeen(existing)) > window
}

// publish only after fresh observations. An error forgets a partial
// recovery and a new blocker resets the clean interval.
func (e *Engine) observeLockSilence(seen []Incident, known bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	live := map[string]bool{}
	for _, i := range seen {
		live[i.ID] = true
	}
	now := e.clock()
	dirty := false
	for i := range e.incidents {
		inc := &e.incidents[i]
		if inc.ResolvedAt != nil || !containsSignal(inc.SignalIDs, signalid.LockContention) {
			continue
		}
		state := e.trackFor(inc.ID)
		state.fastWatch = true
		o := trouble.Clean
		if !known {
			o = trouble.Unknown
		} else if live[inc.ID] {
			o = trouble.Present
		}
		ep := lockEpisode(inc)
		ep.CleanSince = state.cleanSince
		ep = trouble.Advance(ep, o, now)
		state.cleanSince = ep.CleanSince
		if ep.Closed {
			e.resolveInMemory(inc, ResolvedByAuto, "No lock waits seen for a minute.")
			dirty = true
		} else if o != trouble.Present {
			dirty = stopOffering(inc, known) || dirty
		}
	}
	return dirty
}

func stopOffering(inc *Incident, known bool) bool {
	why := "Could not check the lock queue. Waiting for a fresh observation."
	if known {
		why = "The observed lock queue is clear. Checking that it stays clear."
	}
	if inc.RootCause == why {
		return false
	}
	inc.RootCause = why
	inc.RecommendedSQL, inc.RollbackSQL, inc.ActionRisk = "", "", ""
	inc.CausalChain = slices.Clone(inc.CausalChain)
	for i := range inc.CausalChain {
		inc.CausalChain[i].Blocker = nil
	}
	return true
}

func (e *Engine) lockOpen() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, x := range e.incidents {
		if x.ResolvedAt == nil && containsSignal(x.SignalIDs, signalid.LockContention) {
			return true
		}
	}
	return false
}
