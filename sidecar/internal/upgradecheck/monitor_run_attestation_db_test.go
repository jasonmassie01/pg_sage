package upgradecheck

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

func assertMonitorCoverage(t *testing.T, m *Monitor, state string, at time.Time) {
	t.Helper()
	c := m.ReviewCoverage()
	if c.State != state || c.Producer != "upgradecheck" ||
		!slices.Equal(c.Categories, []string{Category}) || !c.At.Equal(at) {
		t.Fatalf("coverage = %+v, want %q at %v", c, state, at)
	}
	if state == analyzer.CoverageSuccess && c.TTL <= monitorInterval {
		t.Fatalf("coverage TTL %v does not outlive the %v run interval", c.TTL,
			monitorInterval)
	}
}

// review-rest-V01: between daily runs the monitor evaluates nothing (so
// findings do not resolve on old evidence), but its last completed run
// still covers upgrade_readiness for review receipts.
func TestMonitorAttestsLastRunBetweenDailyRuns(t *testing.T) {
	d := newDB(t, "")
	now := at("2026-12-15")
	first := now
	m := NewMonitor(d.pool, MonitorOptions{Now: func() time.Time { return now },
		Due: func(int, time.Time) bool { return false }})
	if c := m.ReviewCoverage(); c.State != "" {
		t.Fatalf("coverage before any run: %+v", c)
	}
	if _, err := m.Detect(d.ctx); err != nil {
		t.Fatal(err)
	}
	assertMonitorCoverage(t, m, analyzer.CoverageSuccess, first)
	now = now.Add(time.Hour)
	if _, err := m.Detect(d.ctx); err != nil || len(m.LastEvaluatedCategories()) != 0 {
		t.Fatalf("between runs: evaluated %v, error %v", m.LastEvaluatedCategories(), err)
	}
	assertMonitorCoverage(t, m, analyzer.CoverageSuccess, first)
	now = now.Add(monitorInterval)
	ctx, cancel := context.WithCancel(d.ctx)
	cancel()
	if _, err := m.Detect(ctx); err == nil {
		t.Fatal("cancelled run succeeded")
	}
	assertMonitorCoverage(t, m, analyzer.CoverageFailed, now)
	now = now.Add(time.Minute)
	if _, err := m.Detect(d.ctx); err != nil {
		t.Fatal(err)
	}
	assertMonitorCoverage(t, m, analyzer.CoverageSuccess, now)
}

func TestMonitorWithoutPoolAttestsNothing(t *testing.T) {
	m := NewMonitor(nil, MonitorOptions{})
	if _, err := m.Detect(context.Background()); err == nil {
		t.Fatal("nil pool ran")
	}
	if c := m.ReviewCoverage(); c.State != "" {
		t.Fatalf("nil pool attested %+v", c)
	}
}
