package migration

import (
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

var _ analyzer.CoverageAttestor = (*Detector)(nil)

// detectorCoverage is the latest completed activity poll.
type detectorCoverage struct {
	mu       sync.Mutex
	at       time.Time
	complete bool
}

// ReviewCoverage attests migration_safety for review receipts
// (analyzer.CoverageAttestor): a poll that read the in-flight DDL,
// analysed every statement and persisted every risky one is evidence that
// no unreported risky DDL was running. A poll that could not is failed.
// Nothing is attested before the first poll or without a finding sink.
func (d *Detector) ReviewCoverage() analyzer.Coverage {
	cov := analyzer.Coverage{Producer: "migration",
		Categories: []string{SafetyFindingCategory}}
	if d == nil || d.findingSink == nil {
		return cov
	}
	d.cov.mu.Lock()
	defer d.cov.mu.Unlock()
	if d.cov.at.IsZero() {
		return cov
	}
	cov.At, cov.State = d.cov.at, analyzer.CoverageFailed
	if d.cov.complete {
		cov.State = analyzer.CoverageSuccess
	}
	// The analyzer keeps a success current for at least its own cycle.
	cov.TTL = 3 * d.pollInterval()
	return cov
}

// recordPoll records a poll that started at start.
func (d *Detector) recordPoll(start time.Time, complete bool) {
	d.cov.mu.Lock()
	defer d.cov.mu.Unlock()
	d.cov.at, d.cov.complete = start, complete
}

// pollInterval is the activity poll's interval.
func (d *Detector) pollInterval() time.Duration {
	if d.cfg != nil && d.cfg.PollIntervalSeconds > 0 {
		return time.Duration(d.cfg.PollIntervalSeconds) * time.Second
	}
	return 5 * time.Second
}
