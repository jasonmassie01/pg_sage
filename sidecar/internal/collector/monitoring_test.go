package collector

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestMonitoringReloadPreservesCircuitHistory(t *testing.T) {
	cfg := config.DefaultConfig()
	c := New(nil, cfg, 170000, noopLog)
	c.breaker.consecutiveSkips = 2
	next := config.Clone(cfg)
	next.Safety.CPUCeilingPct = 60
	next.Collector.IntervalSeconds = 120
	c.WithMonitoring(func() *config.Config { return next })
	c.refreshSettings()
	if c.breaker.cpuCeilingPct != 60 || c.breaker.consecutiveSkips != 2 ||
		c.configuredInterval() != 120*time.Second || cfg.Safety.CPUCeilingPct == 60 {
		t.Fatal("settings update reset the breaker or changed another runtime")
	}
}
