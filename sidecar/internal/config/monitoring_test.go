package config

import (
	"context"
	"sync"
	"testing"
)

func TestMonitoringAppliesOneCompleteSnapshotPerCycle(t *testing.T) {
	base := DefaultConfig()
	c := NewConfigController(base, nil, &MonitorSettings{})
	orig := base.Collector.IntervalSeconds
	site := Clone(base)
	site.Collector.IntervalSeconds = 400
	var a, b CycleSettings
	a.Bind(c.MonitorSource(site, DatabaseConfig{}))
	b.Bind(c.MonitorSource(site, DatabaseConfig{AnalyzerIntervalSeconds: 600}))
	before := a.Refresh()
	if before.Collector.IntervalSeconds != 400 {
		t.Fatal("lost local derivation")
	}
	next := c.Desired().Config
	next.Collector.MaxQueries = 123
	next.Analyzer.IntervalSeconds = 300
	next.Retention.SnapshotsDays = 70
	next.Safety.CPUCeilingPct = 85
	next.Postgres.MaxConnections = 15
	result, err := c.Apply(context.Background(), 1, next)
	if err != nil || result.ComponentStatus[MonitoringOwner] != "applied" {
		t.Fatalf("%+v: %v", result, err)
	}
	if a.Current(base) != before || before.Collector.MaxQueries == 123 {
		t.Fatal("active cycle changed midway")
	}
	after := a.Refresh()
	if after.Collector.MaxQueries != 123 || after.Analyzer.IntervalSeconds != 300 ||
		after.Retention.SnapshotsDays != 70 || after.Safety.CPUCeilingPct != 85 ||
		after.Postgres.MaxConnections != base.Postgres.MaxConnections ||
		after.Collector.IntervalSeconds != 400 || base.Collector.IntervalSeconds != orig {
		t.Fatal("mixed active and startup settings")
	}
	if b.Refresh().Analyzer.IntervalSeconds != 600 {
		t.Fatal("overrode database schedule")
	}
	next.Analyzer.IntervalSeconds = 900
	if a.Current(base).Analyzer.IntervalSeconds != 300 {
		t.Fatal("borrowed input pointer")
	}
}

func TestMonitoringConcurrentSnapshotsAndRejection(t *testing.T) {
	c := NewConfigController(DefaultConfig(), nil, &MonitorSettings{})
	base := c.Active().Config
	var cycle CycleSettings
	cycle.Bind(c.MonitorSource(base, DatabaseConfig{}))
	bad := c.Desired().Config
	bad.Collector.IntervalSeconds = -1
	if _, err := c.Apply(context.Background(), 1, bad); err == nil {
		t.Fatal("accepted invalid interval")
	}
	if got := cycle.Refresh().Collector.IntervalSeconds; got != base.Collector.IntervalSeconds {
		t.Fatal("leaked invalid input")
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				v := cycle.Refresh()
				if v.Collector.MaxQueries == 678 && v.Safety.CPUCeilingPct != 77 {
					t.Error("torn update")
				}
			}
		}()
	}
	ok := c.Desired().Config
	ok.Collector.MaxQueries = 678
	ok.Safety.CPUCeilingPct = 77
	_, err := c.Apply(context.Background(), 1, ok)
	wg.Wait()
	if err != nil || cycle.Refresh().Collector.MaxQueries != 678 {
		t.Fatal("commit missing", err)
	}
	var unbound CycleSettings
	if unbound.Refresh() != nil || unbound.Current(nil) != nil {
		t.Fatal("unbound must be inert")
	}
}
