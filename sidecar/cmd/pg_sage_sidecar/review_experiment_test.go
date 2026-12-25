package main

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// No concurrent access tests here: reviewExperiment reads configuration
// once per call and shares nothing it builds; the runner's own slot is
// covered in internal/review/experiment.

// experimentPool is a pool at dsn that never connects in these tests.
func experimentPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pc, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pgxpool.NewWithConfig(t.Context(), pc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// experimentRuntime has every requirement of a clone experiment met.
func experimentRuntime(t *testing.T) (*databaseRuntime, *metaDBState) {
	t.Helper()
	oldMeta, oldFleet := globalMetaState, fleetMgr
	t.Cleanup(func() { globalMetaState, fleetMgr = oldMeta, oldFleet })
	fleetMgr = nil
	meta := &metaDBState{Pool: experimentPool(t, "postgres://u@control.invalid:5432/sage")}
	globalMetaState = meta
	c := config.DefaultConfig()
	c.Review.Enabled, c.Review.DeepReview.Enabled = true, true
	c.Review.DeepReview.CloneExperiments = true
	c.Clone.Provider, c.Clone.MaxCreatesPerHour = clone.DLEAdapter, 4
	c.Clone.DLEEndpoint, c.Clone.DLEToken = "https://dle.invalid", "token"
	price := 2.0
	c.Cost.Rates = []config.CostRate{{Database: "orders", Currency: "USD",
		AsOf: "2026-12-01", ComputePerHour: &price}}
	rt := &databaseRuntime{cfg: c, spec: databaseRuntimeSpec{Name: "orders",
		Pool: experimentPool(t, "postgres://u@orders.invalid:5432/orders")}}
	return rt, meta
}

// tests-quality-04 and cross-concurrency-V01: each gate refuses with its
// own reason and no runner; only a fully configured database gets one.
func TestReviewExperimentRefusals(t *testing.T) {
	separate := "a separate clone receipt database is required"
	quota := "a compute rate and positive clone quota are required"
	for name, tc := range map[string]struct {
		mutate func(*testing.T, *databaseRuntime, *metaDBState)
		want   string
	}{
		"review off": {func(_ *testing.T, rt *databaseRuntime, _ *metaDBState) {
			rt.cfg.Review.Enabled = false
		}, "clone experiments disabled"},
		"deep review off": {func(_ *testing.T, rt *databaseRuntime, _ *metaDBState) {
			rt.cfg.Review.DeepReview.Enabled = false
		}, "clone experiments disabled"},
		"experiments off": {func(_ *testing.T, rt *databaseRuntime, _ *metaDBState) {
			rt.cfg.Review.DeepReview.CloneExperiments = false
		}, "clone experiments disabled"},
		"no control": {func(_ *testing.T, _ *databaseRuntime, m *metaDBState) {
			m.Pool = nil
		}, separate},
		"same pool": {func(_ *testing.T, rt *databaseRuntime, m *metaDBState) {
			m.Pool = rt.spec.Pool
		}, separate},
		"same database": {func(t *testing.T, _ *databaseRuntime, m *metaDBState) {
			m.Pool = experimentPool(t, "postgres://other@orders.invalid:5432/orders")
		}, separate},
		"no rate": {func(_ *testing.T, rt *databaseRuntime, _ *metaDBState) {
			rt.cfg.Cost.Rates = nil
		}, quota},
		"zero quota": {func(_ *testing.T, rt *databaseRuntime, _ *metaDBState) {
			rt.cfg.Clone.MaxCreatesPerHour = 0
		}, quota},
		"no adapter": {func(_ *testing.T, rt *databaseRuntime, _ *metaDBState) {
			rt.cfg.Clone.Provider = "none"
		}, "no configured clone adapter available"},
	} {
		t.Run(name, func(t *testing.T) {
			rt, meta := experimentRuntime(t)
			tc.mutate(t, rt, meta)
			if r, why := rt.reviewExperiment(); r != nil || why != tc.want {
				t.Fatalf("runner %v reason %q, want %q", r, why, tc.want)
			}
		})
	}
	rt, _ := experimentRuntime(t)
	r, why := rt.reviewExperiment()
	if r == nil || why != "" || !r.Approved || r.Database != "orders" ||
		r.Production != rt.spec.Pool || r.Provider == nil {
		t.Fatalf("configured runner %+v, reason %q", r, why)
	}
}

// cross-concurrency-V01: a full-copy restore cannot finish within a review
// episode, so no attempt may spend a clone-create quota slot on it. Each
// adapter is fully configured: without the refusal it would get a runner.
func TestReviewExperimentRefusesFullCopyAdapters(t *testing.T) {
	for _, cloneCfg := range []config.CloneProviderConfig{rdsRestoreCfg(),
		cloudSQLCloneCfg(), alloyDBRestoreCfg(), azureRestoreCfg()} {
		rt, meta := experimentRuntime(t)
		cloneCfg.MaxCreatesPerHour = rt.cfg.Clone.MaxCreatesPerHour
		rt.cfg.Clone = cloneCfg
		adapter, err := cloneProviderFor(cloneCfg, rt.spec.Pool)
		if adapter == nil || err != nil {
			t.Fatalf("%s is not fully configured: %v, %v", cloneCfg.Provider, adapter, err)
		}
		rate := cloneRateFor(rt.cfg.Cost, rt.spec.Name)
		if _, err := pricedRehearsalProvider(adapter, meta.Pool, cloneCfg, rate); err != nil {
			t.Fatalf("%s receipt provider: %v", cloneCfg.Provider, err)
		}
		r, why := rt.reviewExperiment()
		if r != nil || why != "full-copy clone adapters cannot finish within a review episode" {
			t.Fatalf("%s: runner %v reason %q", cloneCfg.Provider, r, why)
		}
	}
}

// The control database may come from the fleet (agents.control_database).
func TestReviewExperimentFleetControlMustDiffer(t *testing.T) {
	rt, meta := experimentRuntime(t)
	meta.Pool = nil
	rt.cfg.Agents.ControlDatabase = "orders"
	fleetMgr = fleet.NewManager(rt.cfg)
	fleetMgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: rt.spec.Pool})
	if r, why := rt.reviewExperiment(); r != nil ||
		why != "a separate clone receipt database is required" {
		t.Fatalf("fleet control is the target: runner %v reason %q", r, why)
	}
}
