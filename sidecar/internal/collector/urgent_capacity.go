package collector

import "context"

// CurrentPressure reads just the current counts. A failed poll never falls back
// to a previous snapshot, which may describe a spike that has already passed.
func (c *Collector) CurrentPressure(ctx context.Context) *SessionPressure {
	if c == nil || ctx.Err() != nil {
		return nil
	}
	var stats SystemStats
	c.readPressure(ctx, &stats)
	if ctx.Err() != nil {
		return nil
	}
	return stats.Pressure
}
