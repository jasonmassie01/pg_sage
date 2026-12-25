package api

import (
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// Real saved and CSV registrations exercise the store fallback in the browser walkthrough.
// No error to propagate here. A miss must leave both connection fields empty.
func TestFleetManagedDBConnectionRejectsPlaceholdersAndReusedNames(t *testing.T) {
	mgr := fleet.NewManager(&config.Config{Mode: "fleet"})
	deps := &DatabaseDeps{Fleet: mgr}
	checkEmpty := func(d *DatabaseDeps, id int) {
		t.Helper()
		conn, pass, found := fleetManagedDBConnection(d, id, "weather")
		if found || conn != "" || pass != "" {
			t.Error("a pending or unrelated registration shadowed the encrypted store")
		}
	}
	checkEmpty(nil, 5)
	checkEmpty(deps, 5)
	cfg := config.DatabaseConfig{Name: "weather", Host: "localhost", Port: 5432, Database: "forecast"}
	for _, phase := range []string{"preparing", "failed"} {
		mgr.RegisterInstance(&fleet.DatabaseInstance{
			Name: "weather", DatabaseID: 5, Config: cfg,
			Status: &fleet.InstanceStatus{Phase: phase},
		})
		checkEmpty(deps, 5)
	}
	cfg.Password = "fixture"
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "weather", DatabaseID: 6, Config: cfg})
	var readers sync.WaitGroup
	for i := 0; i < 8; i++ {
		readers.Go(func() {
			checkEmpty(deps, 5)
			conn, pass, ok := fleetManagedDBConnection(deps, 6, "weather")
			if !ok || conn != cfg.ConnString() || pass != cfg.Password {
				t.Error("runtime connection unavailable to the same registration")
			}
		})
	}
	readers.Wait()
}
