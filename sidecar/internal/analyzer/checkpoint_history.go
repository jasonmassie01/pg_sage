package analyzer

import (
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

type checkpointPoint struct {
	at, walEpoch, requestEpoch time.Time
	wal, requests, limit       int64
}

type checkpointHistory struct {
	samples   []checkpointPoint
	high, low int
	open      bool
}

// observe counts requested saves only. Timed or manual checkpoints
// without accompanying WAL volume cannot trigger an alert.
func (h *checkpointHistory) observe(cur *collector.Snapshot) (int64, bool) {
	s := cur.System
	if cur.CollectedAt.IsZero() || s.WALStatsEpoch.IsZero() ||
		s.CheckpointStatsEpoch.IsZero() || s.MaxWALBytes <= 0 {
		*h = checkpointHistory{}
		return 0, false
	}
	p := checkpointPoint{cur.CollectedAt, s.WALStatsEpoch, s.CheckpointStatsEpoch,
		s.WALBytes, s.CheckpointsRequested, s.MaxWALBytes}
	if n := len(h.samples); n > 0 {
		prev := h.samples[n-1]
		if !p.at.After(prev.at) || !p.walEpoch.Equal(prev.walEpoch) ||
			!p.requestEpoch.Equal(prev.requestEpoch) || p.requests < prev.requests ||
			p.wal < prev.wal || p.limit != prev.limit {
			*h = checkpointHistory{}
		} else if p.at.Sub(prev.at) < 30*time.Second {
			return 0, false
		}
	}
	h.samples = append(h.samples, p)
	for len(h.samples) > 1 && (p.at.Sub(h.samples[1].at) >= time.Hour ||
		p.at.Sub(h.samples[0].at) > 65*time.Minute || len(h.samples) > 130) {
		h.samples = h.samples[1:]
	}
	first := h.samples[0]
	if p.at.Sub(first.at) < time.Hour {
		return 0, false
	}
	return h.evaluate(first, p)
}

func (a *Analyzer) checkpointEvidence(cur *collector.Snapshot) []Finding {
	const cat = "checkpoint_pressure"
	n, known := a.extras.checkpoints.observe(cur)
	if !known {
		if len(a.extras.checkpoints.samples) == 0 {
			a.eval.fail(cat)
		} else {
			a.eval.missing("learning", cat)
		}
		return nil
	}
	a.eval.evaluated(cat)
	if n == 0 {
		// Valid low-WAL traffic counts as coverage. A prior open finding
		// still needs two low-request windows, even after a restart.
		if a.extras.checkpoints.low < 2 {
			a.eval.hold(cat)
		}
		return nil
	}
	return []Finding{{
		Category: cat, Severity: "info", ObjectType: "database", ObjectIdentifier: "checkpoints",
		Title:          fmt.Sprintf("Frequent saves under heavy write load (%d requested in an hour)", n),
		Recommendation: "Check available disk space before raising max_wal_size.",
		Detail:         map[string]any{"requested": n, "max_wal_size_bytes": cur.System.MaxWALBytes},
	}}
}

func (h *checkpointHistory) evaluate(first, p checkpointPoint) (int64, bool) {
	n := p.requests - first.requests
	enough := float64(p.wal-first.wal) >= 0.4*float64(p.limit)*float64(n)
	switch {
	case n >= 6 && enough:
		h.high, h.low = h.high+1, 0
		if h.high >= 2 {
			h.open = true
		}
	case n <= 2:
		h.high, h.low = 0, h.low+1
		if h.low >= 2 {
			h.open = false
		}
	default:
		h.high, h.low = 0, 0
	}
	if h.open && n == 0 {
		return 0, false
	}
	if h.open {
		return n, true
	}
	return 0, h.high == 0
}
