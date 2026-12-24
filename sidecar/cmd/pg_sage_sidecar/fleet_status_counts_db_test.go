package main

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// W-09: findings written after publish (the first look, agent posture)
// reach the fleet status long before the next orchestrator cycle, and the
// count-only refresh does not claim an analyzer run.
func TestFleetOrchestratorRefreshesFindingCountsBetweenCycles(t *testing.T) {
	preserveFleetRuntimeGlobals(t)
	oldEvery := findingCountsEvery
	t.Cleanup(func() { findingCountsEvery = oldEvery })
	findingCountsEvery = 100 * time.Millisecond
	p := incidentStatusPool(t, "finding_counts")
	fleetMgr = fleet.NewManager(&config.Config{Mode: "fleet"})
	inst := &fleet.DatabaseInstance{Name: "probe", Pool: p,
		Config: config.DatabaseConfig{Name: "probe"}, Status: &fleet.InstanceStatus{}}
	fleetMgr.RegisterInstance(inst)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		fleetDBOrchestrator(ctx, fleetCycleDeps{name: "probe", interval: time.Hour})
	}()
	if _, err := p.Exec(ctx, `INSERT INTO sage.findings (category, severity,
		object_type, object_identifier, title, detail, status)
		VALUES ('agent_posture', 'critical', 'role', 'probe_role', 'posture', '{}', 'open'),
		       ('first_look', 'warning', 'database', 'probe', 'first look', '{}', 'open')`,
	); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "the new findings counted", func() bool {
		s := inst.SnapshotStatus()
		return s.FindingsOpen == 2 && s.FindingsCritical == 1 && s.FindingsWarning == 1
	})
	if got := inst.SnapshotStatus(); !got.AnalyzerLastRun.IsZero() {
		t.Fatalf("count refresh set analyzer_last_run to %v", got.AnalyzerLastRun)
	}
}
