package rca

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/notify"
)

// MeasuredProblem is a database-scoped observation from a continuous watcher.
// Only that watcher can confirm recovery. These incidents have no runnable SQL.
type MeasuredProblem struct {
	ClearAfter                time.Duration
	Signal, Subject           string
	Title, Evidence, Recovery string
	At                        time.Time
	Active, Known             bool
}

func (e *Engine) RecordMeasured(ctx context.Context, pool *pgxpool.Pool, m MeasuredProblem) error {
	if e == nil || pool == nil {
		return nil
	}
	if err := e.Hydrate(ctx, pool); err != nil {
		if pressureSignal(m.Signal) && m.Active && m.Known && e.observeMeasured(m) {
			e.queuePressure(m)
		}
		return err
	}
	if !e.observeMeasured(m) && !e.HasPending() && !e.measuredClosePending(m) {
		return nil
	}
	err := e.PersistIncidents(ctx, pool)
	if err != nil && m.Active && m.Known {
		e.queuePressure(m)
	}
	return err
}

func (e *Engine) observeMeasured(m MeasuredProblem) bool {
	if m.Signal == "" || m.Subject == "" || m.Title == "" || m.At.IsZero() {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	item := buildIncident(m.At, "critical", []string{m.Signal}, m.Title,
		[]ChainLink{{Order: 1, Signal: m.Signal, Description: m.Title, Evidence: m.Evidence}},
		[]string{m.Subject}, "", "")
	item.DatabaseName = e.databaseName
	item.liveEvidence = m.Signal == "slot_stalled"
	for i := range e.incidents {
		current := &e.incidents[i]
		if current.ResolvedAt != nil || identityString(current) != identityString(&item) {
			continue
		}
		return e.updateMeasured(current, &item, m)
	}
	if !m.Active || !m.Known {
		return false
	}
	e.insertIncident(&item)
	if item.ID == "" {
		return false
	}
	e.trackFor(item.ID).fastWatch = true
	return true
}

func (e *Engine) measuredClosePending(m MeasuredProblem) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range e.incidents {
		inc := &e.incidents[i]
		if inc.ResolvedAt != nil && containsSignal(inc.SignalIDs, m.Signal) &&
			len(inc.AffectedObjects) > 0 && inc.AffectedObjects[0] == m.Subject {
			return true
		}
	}
	return false
}

func (e *Engine) MeasuredOpen(signal, subject string) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, i := range e.incidents {
		if i.ResolvedAt == nil && containsSignal(i.SignalIDs, signal) && len(i.AffectedObjects) > 0 &&
			i.AffectedObjects[0] == subject {
			return true
		}
	}
	return false
}

func pressureSignal(signal string) bool {
	return signal == "disk_almost_full" || signal == "sync_copy_gone"
}

// A full tablespace or a synchronous commit wait can prevent the very
// first incident insert. Keep retrying that same identity on disk recovery.
func (e *Engine) queuePressure(m MeasuredProblem) {
	if !pressureSignal(m.Signal) {
		return
	}
	e.mu.Lock()
	sender, ok := e.dispatcher.(interface{ QueueEmergency(notify.Event) bool })
	var event notify.Event
	for i := range e.incidents {
		inc := &e.incidents[i]
		if inc.ResolvedAt == nil && !e.trackFor(inc.ID).persisted &&
			containsSignal(inc.SignalIDs, m.Signal) && len(inc.AffectedObjects) > 0 &&
			inc.AffectedObjects[0] == m.Subject {
			event = notify.IncidentDetectedEvent(incidentInfo(inc))
			break
		}
	}
	e.mu.Unlock()
	if ok && event.Type != "" && !sender.QueueEmergency(event) {
		e.logFn("warn", "rca: emergency route unavailable for %s", m.Signal)
	}
}

func (e *Engine) updateMeasured(current, item *Incident, m MeasuredProblem) bool {
	state := e.trackFor(current.ID)
	state.fastWatch = true
	if lastSeen(current).After(m.At) {
		return false
	}
	if !m.Known || m.Active {
		state.cleanSince = time.Time{}
	}
	if !m.Known {
		return false
	}
	if !m.Active && m.ClearAfter > 0 {
		if state.cleanSince.IsZero() {
			state.cleanSince = m.At
		}
		if m.At.Sub(state.cleanSince) < m.ClearAfter {
			return false
		}
	}
	if m.Active {
		refreshOpen(current, item)
	} else {
		current.LastDetectedAt = m.At
		e.resolveInMemory(current, ResolvedByAuto, m.Recovery)
	}
	return true
}
