package collector

import (
	"context"

	"github.com/pg-sage/sidecar/internal/copies"
)

// The history is shared by all consumers of the published snapshot.
// A failed write cannot be mistaken for a complete observation window.
func (c *Collector) recordCopies(ctx context.Context, s *Snapshot) {
	if s.Replication == nil || !s.Available("replication") || c.cfg == nil || c.pool == nil {
		return
	}
	x, err := copies.Record(ctx, c.pool, c.cfg.CloudEnvironment, c.cfg.Analyzer.UnusedIndexWindowDays)
	if err != nil {
		c.logFn("WARN", "collector: replica history unavailable: %v", err)
		s.CopyHistoryFailed = true
		return
	}
	s.Copies = &x
}
