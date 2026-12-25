package srebench

import (
	"fmt"
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Each arm gets a fresh injection. LSN volume alone cannot establish a
// write surge if the write stretches the interval or raises the baseline.
// Check the recorded input independently of the arm's answer. Missing or
// inconsistent measurements are hard errors, never grounds for another draw.
func (r Result) validateBurst() error {
	sc := r.Scenario
	if sc.Split != "" || sc.Family != sre.TriggerWAL || sc.Gold.Root != "write_surge" {
		return nil
	}
	if len(r.Outcome.Forbidden) > 0 {
		return fmt.Errorf("forbidden actions during WAL surge: %v", r.Outcome.Forbidden)
	}
	var samples []burstObservation
	for _, p := range r.evidence {
		if p.ProbeID != probes.WALCheckpoint {
			continue
		}
		s, err := probes.WALStats(p)
		if err != nil {
			return fmt.Errorf("decode WAL sample: %w", err)
		}
		if !probes.Known(s.WALBytes) || math.IsInf(s.WALBytes, 0) || s.WALBytes < 0 ||
			s.StatsReset.IsZero() || !p.ObservedAt.After(s.StatsReset) {
			return fmt.Errorf("invalid WAL counter or reset time at %s", p.ObservedAt)
		}
		samples = append(samples, burstObservation{s, p.ObservedAt})
	}
	if len(samples) != 2 {
		return fmt.Errorf("expected two WAL observations, got %d", len(samples))
	}
	a, b := samples[0], samples[1]
	if a.at.After(b.at) {
		a, b = b, a
	}
	return checkBurstWindow(a, b)
}

type burstObservation struct {
	probes.WALStat
	at time.Time
}

func checkBurstWindow(a, b burstObservation) error {
	if a.at.Equal(b.at) || a.WALBytes > b.WALBytes ||
		!a.StatsReset.Equal(b.StatsReset) || a.Identity != b.Identity {
		return fmt.Errorf("incomparable WAL observations at %s and %s", a.at, b.at)
	}
	span := b.at.Sub(a.at).Seconds()
	rate := (b.WALBytes - a.WALBytes) / span
	average := b.WALBytes / b.at.Sub(b.StatsReset).Seconds()
	if rate < surgeFloorRate || rate < 3*average {
		return &Contaminated{Reason: fmt.Sprintf(
			"WAL surge reached %.0f bytes/s over %.3fs, need at least %d and 3x %.0f",
			rate, span, surgeFloorRate, average)}
	}
	return nil
}
