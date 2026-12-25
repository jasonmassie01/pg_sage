package rubric

import (
	"slices"
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/findingcat"
	"github.com/pg-sage/sidecar/internal/migration"
	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// How a graded category gets a success receipt with no finding open.
const (
	pathRule     = "analyzer rule (AllRules)"
	pathCycle    = "analyzer cycle check (cycle.go)"
	pathProducer = "cycle producer report (producerReport)"
	pathAttestor = "coverage attestor"
)

// receiptPaths names each graded category's production receipt path.
var receiptPaths = map[string]string{
	"wal_archive_failing":   pathRule,
	"wal_archive_stale":     pathRule,
	"inactive_slot":         pathRule,
	"slow_replication_slot": pathRule,
	"stale_statistics":      pathRule,
	"temp_spill":            pathRule,
	"checkpoint_pressure":   pathRule,
	"query_regression":      pathCycle,
	"plan_regression":       pathCycle,
	"extension_drift":       pathCycle,
	"memory_tuning":         pathProducer,
	"wal_tuning":            pathProducer,
	"connection_tuning":     pathProducer,
	"forecast_disk_growth":  pathProducer,
	"migration_safety":      pathAttestor,
	"upgrade_readiness":     pathAttestor,
}

// unknownByDesign are graded categories whose producer reports no
// coverage: with no open finding they stay unknown (docs/review.md).
var unknownByDesign = map[string]string{
	"backup_stale":                  "cloud telemetry upserts findings directly",
	"backup_retention_below_policy": "cloud telemetry upserts findings directly",
	"pitr_window_below_policy":      "cloud telemetry upserts findings directly",
	"instance_rightsize":            "cost evaluates right-sizing outside the cycle",
}

// attestors are the production attestors, unstarted.
func attestors() []analyzer.CoverageAttestor {
	mcfg := &config.MigrationConfig{Enabled: true, ActivityPolling: true}
	return []analyzer.CoverageAttestor{
		migration.NewDetector(nil, nil, mcfg, func(string, string, ...any) {}),
		upgradecheck.NewMonitor(nil, upgradecheck.MonitorOptions{}),
	}
}

func attested(category, producer string) bool {
	for _, a := range attestors() {
		c := a.ReviewCoverage()
		if c.Producer == producer && slices.Contains(c.Categories, category) {
			return true
		}
	}
	return false
}

func ruleCategory(category string) bool {
	for _, r := range analyzer.AllRules {
		if slices.Contains(r.Categories, category) {
			return true
		}
	}
	return false
}

// review-rest-06: every graded finding category has a production path to
// a success receipt, or is listed as unknown by design. A new or renamed
// category, or a producer outside the cycle, fails here instead of
// silently capping grades.
func TestEveryGradedCategoryHasAReceiptProducer(t *testing.T) {
	graded := findingCategories(V1())
	cycle := analyzer.ReceiptProducers()
	for _, category := range graded {
		c, ok := findingcat.Lookup(category)
		if !ok {
			t.Errorf("%s: not a finding category", category)
			continue
		}
		path, mapped := receiptPaths[category]
		_, excluded := unknownByDesign[category]
		inCycle := slices.Contains(cycle, c.Producer)
		var good bool
		switch {
		case mapped == excluded:
			t.Errorf("%s: map it to exactly one receipt path or unknown-by-design", category)
			continue
		case excluded:
			good = !inCycle && !attested(category, c.Producer)
		case path == pathRule:
			good = c.Producer == findingcat.ProducerAnalyzer && ruleCategory(category)
		case path == pathCycle:
			good = c.Producer == findingcat.ProducerAnalyzer
		case path == pathProducer:
			good = inCycle && c.Producer != findingcat.ProducerAnalyzer
		case path == pathAttestor:
			good = !inCycle && attested(category, c.Producer)
		}
		if !good {
			t.Errorf("%s (producer %s): no production receipt path %q", category,
				c.Producer, path)
		}
	}
	for category := range receiptPaths {
		if !slices.Contains(graded, category) {
			t.Errorf("%s: mapped but not graded", category)
		}
	}
	for category := range unknownByDesign {
		if !slices.Contains(graded, category) {
			t.Errorf("%s: listed unknown-by-design but not graded", category)
		}
	}
}
