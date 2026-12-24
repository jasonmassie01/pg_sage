package main

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Fleet startup has process-wide state. Keep these fixtures serial.
func newFleetFixture(t *testing.T) {
	t.Helper()
	base := parityBaseConfig(t, testdb.CreateDatabase(t, "fleet"))
	preserveParityGlobals(t, base)
	cfg.Mode = "fleet"
	cfg.FleetLearning.ControlDatabase = "control"
	cfg.Databases = []config.DatabaseConfig{parityDatabaseConfig(base, "control")}
}

func prepareFleetLogin(t *testing.T) {
	t.Helper()
	cfg.DataDir = t.TempDir()
	// Fail the fixture instead of entering the real startup wait loop.
	name, waiting, _ := chooseControl(inspectMembers(cfg.Databases), cfg.FleetLearning.ControlDatabase)
	if name == "" {
		t.Fatalf("no login database available, waiting for %v", waiting)
	}
	pool = connectLoginDatabase()
	selected := loginDatabase.Load()
	if selected == nil || selected.db != pool || selected.name != name || selected.install == "" {
		t.Fatalf("startup did not pin the login pool and installation for %q", name)
	}
}

func saveLoginState() func() {
	login := loginDatabase.Load()
	waiting, preparing := startupPage.waiting.Load(), startupPage.preparing.Load()
	away := startupPage.away.Load()
	ledger := activeLLMUsageLedger.Load()
	usage, store := llmUsageAttribution.Load(), activeLLMAttributionStore.Load()
	return func() {
		if selected := loginDatabase.Swap(login); selected != nil && selected != login {
			selected.db.Close()
		}
		startupPage.waiting.Store(waiting)
		startupPage.preparing.Store(preparing)
		startupPage.away.Store(away)
		activeLLMUsageLedger.Store(ledger)
		llmUsageAttribution.Store(usage)
		activeLLMAttributionStore.Store(store)
	}
}
