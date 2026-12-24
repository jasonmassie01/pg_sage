package config

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
)

const MonitoringOwner = "monitoring"

// Only fields that all relevant readers can adopt at a cycle boundary
// are advertised as live. Execution and schema-guard gates have separate
// consumers. They retain startup semantics until every reader participates.
func monitoringField(path string) bool {
	switch path {
	case "safety.query_timeout_ms", "safety.cpu_ceiling_pct":
		return true
	case "analyzer.schema_guard_ddl_debounce_seconds", "analyzer.unused_index_window_days",
		"analyzer.disabled_rules", "advisor.memory_enabled", "advisor.vacuum_enabled",
		"advisor.budget_proposals":
		return false
	}
	return strings.HasPrefix(path, "collector.") ||
		(strings.HasPrefix(path, "analyzer.") && !strings.HasPrefix(path, "analyzer.lock_chain.")) ||
		strings.HasPrefix(path, "advisor.") || strings.HasPrefix(path, "retention.")
}

// MonitorSettings records fields the controller has changed since boot.
// Copying a full global config over a local runtime would erase capability
// checks and per-database derived settings unrelated to the edit.
type MonitorSettings struct {
	fields atomic.Pointer[monitorFields]
}

type monitorFields struct {
	generation      uint64
	paths, previous []string
}

type monitorEdit struct {
	owner         *MonitorSettings
	before, after *monitorFields
}

func (*MonitorSettings) Name() string { return MonitoringOwner }

func (m *MonitorSettings) Prepare(_ context.Context, active, next ConfigSnapshot) (
	PreparedReconfiguration, error) {
	if active.Config == nil || next.Config == nil {
		return nil, errors.New("missing monitoring settings")
	}
	before := m.fields.Load()
	after := &monitorFields{generation: next.Generation}
	if before != nil {
		after.previous = before.paths
		after.paths = slices.Clone(before.paths)
	}
	for _, key := range changedConfigPaths(active.Config, next.Config) {
		if monitoringField(key) && !slices.Contains(after.paths, key) {
			after.paths = append(after.paths, key)
		}
	}
	return &monitorEdit{owner: m, before: before, after: after}, nil
}

func (e *monitorEdit) Commit(context.Context) error   { e.owner.fields.Store(e.after); return nil }
func (e *monitorEdit) Rollback(context.Context) error { e.owner.fields.Store(e.before); return nil }
func (*monitorEdit) Drain(context.Context) error      { return nil }

// MonitorSource overlays only active values. An owner committing before
// a later owner refuses the revision never exposes uncommitted settings.
func (c *ConfigController) MonitorSource(base *Config, db DatabaseConfig) func() *Config {
	if c == nil || c.monitor.Load() == nil || base == nil {
		return nil
	}
	return func() *Config {
		active := c.active.Load()
		patch := c.monitor.Load().fields.Load()
		var keys []string
		if patch != nil {
			keys = patch.paths
			if patch.generation > active.Generation {
				keys = patch.previous
			}
		}
		RLockForHotReload()
		out := configWithPaths(base, active.Config, keys)
		RUnlockForHotReload()
		if db.CollectorIntervalSeconds > 0 {
			out.Collector.IntervalSeconds = db.CollectorIntervalSeconds
		}
		if db.AnalyzerIntervalSeconds > 0 {
			out.Analyzer.IntervalSeconds = db.AnalyzerIntervalSeconds
		}
		return out
	}
}

// CycleSettings is bound once before Run. Each independently scheduled
// consumer takes a detached snapshot when starting a cycle. Status readers
// can inspect the current cycle without waiting for a long catalog scan.
type CycleSettings struct {
	load    func() *Config
	current atomic.Pointer[Config]
}

func (s *CycleSettings) Bind(load func() *Config) { s.load = load }
func (s *CycleSettings) Refresh() *Config {
	if s.load == nil {
		return nil
	}
	next := s.load()
	if next != nil {
		s.current.Store(next)
	}
	return next
}
func (s *CycleSettings) Current(base *Config) *Config {
	if v := s.current.Load(); v != nil {
		return v
	}
	return base
}
