package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/querystore"
)

// Hourly anchors rotate too often to show interruptions inside a day.
// Keep only affected OIDs. Churn beyond the compact record suspends
// pricing for everyone until the next continuous period.
const maxRelationBreaks = 64

type relationContinuity struct {
	At       time.Time            `json:"at"`
	Reset    time.Time            `json:"reset,omitzero"`
	Unpaired time.Time            `json:"unpaired,omitzero"`
	Changed  map[uint32]time.Time `json:"changed,omitempty"`
}

// The daily query buckets can look back a pair before their first
// hour. The opening catalog can be a further lookback before that.
func oldestPriceObservation(at time.Time) time.Time {
	return at.UTC().Truncate(time.Hour).Add(-24*time.Hour - 2*querystore.AnchorLookback)
}

func (s *Snapshot) rememberContinuity(prev *Snapshot) *relationContinuity {
	m := &relationContinuity{At: s.CollectedAt.UTC().Truncate(time.Microsecond)}
	last := s.System.RelationContinuity
	s.System.RelationContinuity = m
	if prev != nil {
		last = prev.System.RelationContinuity
	}
	if last == nil || last.At.IsZero() || !last.At.Before(m.At) {
		if prev != nil || last != nil {
			m.blockAll()
		}
		return m
	}
	m.Reset, m.Unpaired = last.Reset, last.Unpaired
	oldest := oldestPriceObservation(m.At)
	for oid, when := range last.Changed {
		if !when.Before(oldest) {
			m.block(oid, when)
		}
	}
	return m
}

func (m *relationContinuity) blockAll() {
	m.Reset = m.At
	m.Changed = nil
}

func (m *relationContinuity) block(oid uint32, at time.Time) {
	if !at.After(m.Reset) {
		return
	}
	if oid == 0 || len(m.Changed) >= maxRelationBreaks && m.Changed[oid].IsZero() {
		m.blockAll()
		return
	}
	if m.Changed == nil {
		m.Changed = make(map[uint32]time.Time)
	}
	m.Changed[oid] = at
}

// ObservedSince reports whether the live observation chain permits an
// older counter pair. Identity and epoch checks on both endpoints still apply.
func (s *Snapshot) ObservedSince(oid uint32, start time.Time) bool {
	m := s.System.RelationContinuity
	return m != nil && oid != 0 && !start.IsZero() && start.Before(m.At) &&
		m.At.UnixMicro() == s.CollectedAt.UnixMicro() &&
		!m.Reset.After(start) && !m.Unpaired.After(start) && !m.Changed[oid].After(start)
}

// Read the latest system marker first. Missing or invalid evidence
// disqualifies the earlier period without loading any catalog documents.
const lastContinuitySQL = `/* pg_sage collector */
SELECT s.collected_at, CASE WHEN octet_length(s.data->>'relation_continuity') <= 4096
       THEN s.data->'relation_continuity' END
  FROM sage.snapshots s
 WHERE {db:s} AND s.category='system' AND s.collected_at >= $1
 ORDER BY s.collected_at DESC, s.id DESC LIMIT 1`

// Compare one prior observation for changes only. Prior counters must
// never become live rates or alter the first publication's freshness.
func (c *Collector) observeStartup(ctx context.Context, s *Snapshot) {
	bound := catalogread.FromSafety(c.currentConfig().Safety).Statement
	if bound <= 0 {
		bound = catalogread.Default().Statement
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	store := histstore.Resolve(c.pool)
	mark, err := priorContinuity(ctx, store, s.CollectedAt)
	if err != nil {
		c.logFn("WARN", "optimizer cannot resume the earlier counter period: %v", err)
	}
	if mark == nil {
		s.ObserveRelations(nil)
		s.System.RelationContinuity.blockAll()
		return
	}
	last, err := priorRelations(ctx, store, mark, s.CollectedAt)
	if err != nil {
		c.logFn("WARN", "optimizer cannot compare the previous catalog: %v", err)
		s.System.RelationContinuity = mark
		s.ObserveRelations(nil)
		m := s.System.RelationContinuity
		m.Unpaired = m.At // retain the previous known changes, but reject older openings
		return
	}
	s.ObserveRelations(last)
	_, close := s.relationBounds()
	for i := range s.Tables {
		t := &s.Tables[i]
		w := t.window
		if w.elapsed > 0 {
			w.start, w.next, w.elapsed = t.sample(close), relationStart{}, 0
		}
	}
}

func priorContinuity(ctx context.Context, store histstore.Store,
	at time.Time) (*relationContinuity, error) {
	var when time.Time
	var raw []byte
	err := store.QueryRow(ctx, lastContinuitySQL, oldestPriceObservation(at)).Scan(&when, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read previous system observation: %w", err)
	}
	var m relationContinuity
	if len(raw) == 0 || len(raw) > 4096 {
		return nil, errors.New("missing or oversized relation history marker")
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode prior relation history: %w", err)
	}
	if !when.Equal(m.At) || !when.Before(at) || m.Reset.After(when) ||
		m.Unpaired.After(when) || len(m.Changed) > maxRelationBreaks {
		return nil, errors.New("inconsistent relation history marker")
	}
	for oid, t := range m.Changed {
		if oid == 0 || t.IsZero() || t.After(when) {
			return nil, errors.New("invalid relation change time")
		}
	}
	return &m, nil
}
