package upgradecheck

import (
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

var _ analyzer.CoverageAttestor = (*Monitor)(nil)

// coverageTTL keeps a daily run's receipt current until the next run,
// which starts in the first analyzer cycle after monitorInterval.
const coverageTTL = monitorInterval + 2*time.Hour

// ReviewCoverage attests upgrade_readiness for review receipts
// (analyzer.CoverageAttestor) from the latest run: a completed run is a
// success until the next is due, a failed one is failed. Between runs it
// evaluates nothing for resolution (LastEvaluatedCategories), but its last
// run still covers the review grade.
func (m *Monitor) ReviewCoverage() analyzer.Coverage {
	m.mu.Lock()
	defer m.mu.Unlock()
	cov := analyzer.Coverage{Producer: "upgradecheck", Categories: []string{Category}}
	if m.attempted.IsZero() {
		return cov
	}
	cov.At, cov.State, cov.TTL = m.attempted, analyzer.CoverageFailed, coverageTTL
	if m.attempted.Equal(m.lastRun) {
		cov.State = analyzer.CoverageSuccess
	}
	return cov
}
