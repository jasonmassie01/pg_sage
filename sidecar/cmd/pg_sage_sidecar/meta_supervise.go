package main

import (
	"context"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/supervise"
	"time"
)

// A shutdown-scoped loop owns preparation. No caller can strand a schema
// step by closing a browser. Deletions and shutdown cancel the active job.
func superviseMembers(state *metaDBState) {
	state.preparation = supervise.New(shutdownCtx, 4, func(ctx context.Context, id int) {
		prepareRegistration(ctx, state, id)
	})
	preparingMembers.Add(1)
	go func() {
		defer preparingMembers.Done()
		defer state.preparation.Wait()
		pollRegistrations(shutdownCtx, state)
		fleetReconnectLoop(shutdownCtx, state)
	}()
}

func pollRegistrations(ctx context.Context, state *metaDBState) {
	rows, err := state.Store.List(ctx)
	if err != nil {
		logWarn("meta-db", "cannot read registrations. Retrying in %s.", fleetReconnectInterval)
		return
	}
	for _, id := range reconcileIDs(rows, fleetMgr.Instances()) {
		state.preparation.Submit(id)
	}
}

func prepareRegistration(ctx context.Context, state *metaDBState, id int) {
	inst := fleetMgr.GetInstanceByDatabaseID(id)
	if inst != nil && inst.Pool == nil && !fleetMgr.InstanceStopped(inst) {
		inst.UpdateStatus(func(s *fleet.InstanceStatus) {
			s.Phase = "preparing"
			s.Error = "Preparing this database."
			s.Step, s.Steps, s.NextTry = 0, 0, nil
		})
		ctx = schema.WithProgress(ctx, func(n, total int) {
			inst.UpdateStatus(func(s *fleet.InstanceStatus) {
				s.Step, s.Steps = n, total
			})
		})
	}
	var report metaReconcileReport
	reconcileMetaDatabase(ctx, fleetMgr, state, id, &report)
	if ctx.Err() != nil || len(report.Errors) == 0 {
		return
	}
	for _, err := range report.Errors {
		if inst != nil && inst.Pool == nil {
			logStorePrepareFailure(inst.Name, err)
		} else {
			logWarn("meta-db", "reconcile: %v", err)
		}
	}
	if current := fleetMgr.GetInstanceByDatabaseID(id); current != nil && current.Pool == nil {
		retry := time.Now().Add(fleetReconnectInterval)
		current.UpdateStatus(func(s *fleet.InstanceStatus) {
			s.Phase = "waiting"
			s.Error = "Could not prepare this database. Check access and the server log. Retrying."
			s.NextTry = &retry
		})
	}
}
