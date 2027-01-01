package main

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/drill"
)

// Test the real scheduler and its history binding. An instrumented callback counts
// dispatches. No external restore is needed for this decision. The worker is joined
// before changing the fixture. Concurrent starts have separate scheduler tests.
func TestRestoreEvidenceRegistrationSchedule(t *testing.T) {
	mgr, release := drillWiringFixture(t)
	defer release()
	ctx := t.Context()
	instance := mgr.GetInstance("live")
	instance.DatabaseID = 16
	pool := instance.Pool
	withGlobalDrillBlock(t, pool, `{"enabled": true, "kinds": ["full_copy"]}`)
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.Clone.AllowFullCopy = true
	cfg.Drill.Command = config.DrillCommandConfig{
		RestoreArgv: []string{"/bin/false"}, DestroyArgv: []string{"/bin/false"},
	}
	targets, history := restoreDrillTargets(ctx, cfg, cfg.Clone, mgr, nil)
	if len(targets) != 1 || targets[0].Database != "live" || history["live"] == nil {
		t.Fatal("expected one scheduled target and its control store")
	}
	review := reviewDrills{databaseRuntimeSpec{
		Name: instance.Name, DatabaseID: instance.DatabaseID, Pool: pool,
	}}
	now := time.Now().UTC().Truncate(time.Second)
	next := drill.Result{Database: "live", DatabaseID: 15, Provider: clone.CommandAdapter,
		Kind: clone.KindFullCopy, Passed: true, RequestedAt: now.Add(-time.Minute),
		FinishedAt: now.Add(-10 * time.Second)}
	writer := drill.NewStore(pool)
	for _, id := range []int{15, 16} {
		next.DatabaseID = id
		row, err := writer.Record(ctx, next)
		if err != nil || row <= 0 {
			t.Fatalf("record %d returned id %d, err %v", id, row, err)
		}
		checkRegistrationReview(t, review, id == 16, row)
		checkRegistrationDispatch(t, targets[0], history, now, id == 15)
	}
}

func checkRegistrationReview(t *testing.T, review reviewDrills, active bool, row int64) {
	t.Helper()
	ctx := t.Context()
	last, err := review.LastPassedResult(ctx, "live")
	if err != nil || (last != nil) != active ||
		(last != nil && (last.ID != row || last.DatabaseID != 16)) {
		t.Errorf("review has pass=%v, want %v, err=%v", last != nil, active, err)
	}
	attempt, found, err := review.LastAttempt(ctx, "live")
	if err != nil || found != active || attempt.Passed != active {
		t.Errorf("review has attempt=%v, want %v, err=%v", found, active, err)
	}
}

func checkRegistrationDispatch(t *testing.T, target drill.Target, history drillHistories,
	now time.Time, due bool) {
	t.Helper()
	calls := 0
	target.Run = func(context.Context) { calls++ }
	scheduler := drill.Scheduler{History: history, Now: func() time.Time { return now }}
	names := scheduler.Pass(t.Context(), []drill.Target{target})
	scheduler.Wait()
	if due && (calls != 1 || len(names) != 1 || names[0] != target.Database) {
		t.Errorf("replacement is due, got %d calls and %d starts", calls, len(names))
	}
	if !due && (calls != 0 || len(names) != 0) {
		t.Errorf("just restored current source, got %d calls and %d starts", calls, len(names))
	}
}
