package main

import (
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/review/experiment"
)

func (rt *databaseRuntime) reviewPilotEnabled() bool {
	return rt.cfg != nil && rt.cfg.Review.ProposalsAllowed()
}

// Only the explicit pilot switch revokes dispatch of an already approved
// change. Stopping the read scheduler blocks new proposals and decisions.
func (rt *databaseRuntime) reviewDispatchEnabled() bool {
	return rt.cfg != nil && rt.cfg.Review.DeepReview.ProposalsEnabled
}

func (rt *databaseRuntime) reviewExperiment() (*experiment.Runner, string) {
	cfg := rt.cfg
	if cfg == nil || !cfg.Review.Enabled || !cfg.Review.DeepReview.Enabled ||
		!cfg.Review.DeepReview.CloneExperiments {
		return nil, "clone experiments disabled"
	}
	control := controlPoolOf(cfg, fleetMgr, globalMetaState)
	if control == nil || rt.spec.Pool == nil || control == rt.spec.Pool {
		return nil, "a separate clone receipt database is required"
	}
	a, b := control.Config().ConnConfig, rt.spec.Pool.Config().ConnConfig
	if a.Host == b.Host && a.Port == b.Port && a.Database == b.Database {
		return nil, "a separate clone receipt database is required"
	}
	rate := cloneRateFor(cfg.Cost, rt.spec.Name)
	if rate == nil || cfg.Clone.MaxCreatesPerHour <= 0 {
		return nil, "a compute rate and positive clone quota are required"
	}
	if fullCopyAdapter(cfg.Clone.Provider) {
		// The adapter refuses a deadline shorter than its restore deadline
		// (30 minutes or more) only after the receipt took a quota slot.
		return nil, "full-copy clone adapters cannot finish within a review episode"
	}
	adapter, err := cloneProviderFor(cfg.Clone, rt.spec.Pool)
	if err != nil {
		rt.warnExperiment("clone adapter", err)
	}
	if adapter == nil || err != nil {
		return nil, "no configured clone adapter available"
	}
	provider, err := pricedRehearsalProvider(adapter, control, cfg.Clone, rate)
	if err != nil {
		rt.warnExperiment("clone receipt provider", err)
		return nil, "clone receipt provider configuration invalid"
	}
	return &experiment.Runner{Production: rt.spec.Pool, Database: rt.spec.Name,
		Approved: true, Provider: provider, MaxAge: time.Hour,
		Timeout: rehearsalMaxDuration(cfg.Clone)}, ""
}

// fullCopyAdapter reports whether adapter restores a whole instance.
func fullCopyAdapter(adapter string) bool {
	switch adapter {
	case clone.RDSRestoreAdapter, clone.CloudSQLCloneAdapter,
		clone.AlloyDBRestoreAdapter, clone.AzureRestoreAdapter:
		return true
	}
	return false
}

// experimentWarned is the last clone experiment setup error logged per
// database: the coordinator is rebuilt on every tick, so each distinct
// error is logged once. The review stage keeps a generic reason.
var experimentWarned sync.Map

func (rt *databaseRuntime) warnExperiment(what string, err error) {
	msg := what + ": " + err.Error()
	if prev, seen := experimentWarned.Swap(rt.spec.Name, msg); seen && prev == msg {
		return
	}
	logWarn(rt.spec.Scope, "db %q: Deep Review clone experiments are unavailable: %s",
		rt.spec.Name, msg)
}
