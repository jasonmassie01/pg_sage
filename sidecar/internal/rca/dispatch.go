package rca

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

const pendingLimit = 100

// HasPending lets quiet fast-path ticks retry even a durable resolution
// whose incident is no longer in memory.
func (e *Engine) HasPending() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.pending) > 0
}

// enqueuePage runs under mu. Evict a resolution ahead of an unreported opening.
func (e *Engine) enqueuePage(p pendingEvent) {
	e.pending = append(e.pending, p)
	if len(e.pending) <= pendingLimit {
		return
	}
	i := slices.IndexFunc(e.pending, func(p pendingEvent) bool {
		return p.event.Type == "incident_resolved"
	})
	i = max(0, i)
	old := e.pending[i]
	e.pending = slices.Delete(e.pending, i, i+1)
	e.logFn("warn", "rca: pending queue full, dropped %s for incident %s",
		old.event.Type, old.incident.ID)
}

// Capture the evidence before another sighting can refresh the live chain.
func eventSnapshot(inc Incident) Incident {
	inc.CausalChain = slices.Clone(inc.CausalChain)
	inc.SignalIDs = slices.Clone(inc.SignalIDs)
	inc.AffectedObjects = slices.Clone(inc.AffectedObjects)
	return inc
}

// page constructs a fresh summary on each attempt. The model has no path
// to the event or to the durable outbox.
func (p pendingEvent) page() notify.Event {
	ev := p.event
	if !narratedEvent(ev.Type) {
		return ev
	}
	n := DeterministicNarration(p.incident)
	ev.Data = maps.Clone(ev.Data)
	ev.Data["narrative"] = n.Text
	ev.Data["narrative_source"] = n.Source
	ev.Body += "\n\nSummary (deterministic): " + n.Text
	return ev
}

func (p *pendingEvent) skipCompleted(outcomes []notify.ChannelOutcome) {
	skip := maps.Clone(p.event.SkipChannels)
	if skip == nil {
		skip = make(map[int]bool)
	}
	for _, out := range outcomes {
		switch out.Status {
		case notify.OutcomeQueued, notify.OutcomeSent, notify.OutcomeHeld, notify.OutcomeMuted:
			skip[out.ChannelID] = true
		}
	}
	p.event.SkipChannels = skip
}

// A single bounded deadline covers the batch. cycleMu serializes dispatchers
// while mu remains available for readers and for new observations.
func (e *Engine) dispatchEvents(ctx context.Context, d EventDispatcher,
	batch []pendingEvent) []pendingEvent {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var failed, sent []pendingEvent
	for i, p := range batch {
		if ctx.Err() != nil {
			failed = append(failed, batch[i:]...)
			break
		}
		_, outcomes, err := d.SubmitWithOutcomes(ctx, p.page())
		if err != nil {
			e.logFn("warn", "rca: dispatch %s for incident %s: %v",
				p.event.Type, p.incident.ID, err)
			p.skipCompleted(outcomes)
			failed = append(failed, p)
			continue
		}
		if narratedEvent(p.event.Type) {
			sent = append(sent, p)
		}
	}
	e.mu.Lock()
	e.pending = failed
	e.mu.Unlock()
	return sent
}
