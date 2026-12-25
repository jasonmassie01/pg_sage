package main

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/migration"
	"github.com/pg-sage/sidecar/internal/store"
)

// No concurrent access tests here: the detector's own locking is covered
// in internal/migration; this file checks the wiring.

// review-rest-01: migration_safety is attested by the activity poll; with
// no poll the producer is reported disabled, never left "unavailable".
func TestMigrationCoverageWiring(t *testing.T) {
	mcfg := &config.MigrationConfig{Enabled: true, ActivityPolling: true}
	detector, _ := newMigrationDetectors(wiringPool, testMigrationAdvisor(mcfg),
		store.NewMigrationSafetyFindingStore(wiringPool), mcfg, false)
	if got := migrationCoverage(detector); got != analyzer.CoverageAttestor(detector) {
		t.Fatalf("activity poll not attesting: %#v", got)
	}
	for name, d := range map[string]*migration.Detector{"off": nil} {
		cov := migrationCoverage(d).ReviewCoverage()
		if cov.State != analyzer.CoverageDisabled || cov.Producer != "migration" ||
			len(cov.Categories) != 1 || cov.Categories[0] != migration.SafetyFindingCategory {
			t.Fatalf("%s: coverage %+v", name, cov)
		}
	}
}
