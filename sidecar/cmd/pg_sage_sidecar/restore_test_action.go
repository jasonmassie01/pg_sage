package main

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/drill"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// A production agent must never use an older successful drill after a failure.
// History remains available in the recovery detail.
type currentRestore struct{ *drill.Store }

func (s currentRestore) LastPassed(ctx context.Context, name string) (time.Time, error) {
	rows, err := s.History(ctx, name, 1)
	if err != nil || len(rows) != 1 || !rows[0].Passed || rows[0].FinishedAt.After(time.Now()) {
		return time.Time{}, err
	}
	return rows[0].FinishedAt, nil
}

type manualDrills struct {
	ctx   context.Context
	c     *config.Config
	clone config.CloneProviderConfig
	mgr   *fleet.DatabaseManager
	meta  *metaDBState
	s     *drill.Scheduler
}

var liveDrills atomic.Pointer[manualDrills]

type lateRestoreTest struct{ mgr *fleet.DatabaseManager }

func (l lateRestoreTest) Running(inst *fleet.DatabaseInstance) bool {
	m := liveDrills.Load()
	return m != nil && m.mgr == l.mgr && inst != nil && slices.Contains(m.s.Running(), inst.Name)
}

func (m *manualDrills) target(ctx context.Context, inst *fleet.DatabaseInstance) (drill.Target, error) {
	config.RLockForHotReload()
	c := config.Clone(m.c)
	config.RUnlockForHotReload()
	if !c.Drill.Command.Configured() && (m.clone.Provider == "" || m.clone.Provider == "none") {
		return drill.Target{}, drill.ErrDisabled
	}
	for _, db := range drillInstances(c, m.mgr, m.meta) {
		if db.name != inst.Name || db.pool != inst.Pool {
			continue
		}
		doc, err := drillPolicyOf(ctx, db)
		if err != nil {
			return drill.Target{}, err
		}
		if !doc.On() {
			return drill.Target{}, drill.ErrDisabled
		}
		return drillTarget(ctx, c, m.clone, db, doc, sharedNotifyDispatcher(db.runtime))
	}
	return drill.Target{}, drill.ErrDisabled
}

func (l lateRestoreTest) Start(ctx context.Context, inst *fleet.DatabaseInstance,
	accepted string) (string, error) {
	m := liveDrills.Load()
	if m == nil || m.mgr != l.mgr || inst == nil {
		return "", drill.ErrDisabled
	}
	if !fleetLeaderAllows("manual restore") {
		return "", errors.New("not the restore leader")
	}
	if l.Running(inst) {
		return "", drill.ErrRunning
	}
	t, err := m.target(ctx, inst)
	if err != nil {
		return "", err
	}
	if t.KindAllowed() != nil {
		return "", drill.ErrDisabled
	}
	if t.Kind == clone.KindFullCopy {
		if t.CostLabel == "" {
			t.CostLabel = "Full copy billed by your provider. Estimate unavailable."
		}
		if accepted != t.CostLabel {
			return t.CostLabel, api.ErrRestoreCost
		}
	}
	err = l.mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		if _, err := op.ValidateReplacement(inst.Name, inst.Name, inst); err != nil {
			return err
		}
		if inst.Executor == nil {
			return api.ErrRestoreStopped
		}
		state, err := inst.Executor.StopState(ctx)
		if err != nil || state != executor.StopClear {
			return api.ErrRestoreStopped
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return m.s.StartNow(m.ctx, t)
	})
	return t.CostLabel, err
}
