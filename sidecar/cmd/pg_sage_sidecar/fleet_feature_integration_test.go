package main

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/startup"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestFleetLLMFeatureOwnersHonorIndependentEnableFlags(t *testing.T) {
	state, _, _ := metaLifecycleFixture(t)
	prepareMetaGlobals(t)
	cfg.LLM.Enabled = true
	cfg.LLM.APIKey = "fixture-key-never-used"
	cfg.LLM.Endpoint = "http://127.0.0.1:1/v1/chat/completions"
	cfg.LLM.FleetTokenBudgetDaily = 1000
	initializeFleetBudget([]string{"managed-a"})
	llmClient = llm.New(&cfg.LLM, nil)
	version := detectPGVersion(state.Pool)
	for _, enabled := range []bool{false, true} {
		cfg.Tuning.Enabled, cfg.Advisor.Enabled, cfg.Tuner.Enabled = enabled, enabled, enabled
		cfg.Tuner.LLMEnabled = enabled
		cfg.LLM.OptimizerLLM.Enabled = enabled
		cfg.LLM.OptimizerLLM.FallbackToGeneral = enabled
		rt := featureTestRuntime(t, state.Pool, version, true)
		opt, adv, tuner := rt.newTuningAgent(nil), rt.newAdvisor(), rt.newTuner()
		if (opt != nil) != enabled || (adv != nil) != enabled || (tuner != nil) != enabled {
			t.Fatalf("enabled=%v feature owners do not match flags", enabled)
		}
		if rt.generalLLM == nil || rt.llmManager == nil || rt.generalLLM == llmClient {
			t.Fatal("fleet reused global client or omitted per-database feature owners")
		}
	}
	// With LLM unavailable for the database, the LLM features are true nil
	// interfaces; the rule-based tuner still runs, as it always has in
	// standalone and YAML fleet (meta-db dropped it: G5-I07).
	rt := featureTestRuntime(t, state.Pool, version, false)
	opt, adv, tuner := rt.newTuningAgent(nil), rt.newAdvisor(), rt.newTuner()
	if opt != nil || adv != nil || rt.modelReady() {
		t.Fatal("unavailable LLM left a live or typed-nil feature interface")
	}
	if tuner == nil {
		t.Fatal("the rule-based tuner was dropped with the LLM")
	}
}

// featureTestRuntime is a runtime shell for exercising feature builders;
// its workers stop when the test ends.
func featureTestRuntime(
	t *testing.T, pool *pgxpool.Pool, version int, llmAllowed bool,
) *databaseRuntime {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	rt := &databaseRuntime{
		spec: databaseRuntimeSpec{
			Scope: "fleet", Name: "managed-a", Pool: pool,
			Config: config.DatabaseConfig{LLMEnabled: &llmAllowed},
		},
		ctx: ctx, cancel: cancel, workers: &sync.WaitGroup{},
		checks: &startup.CheckResult{PGVersionNum: version},
	}
	rt.cfg = rt.runtimeConfig()
	rt.collector = collector.New(pool, rt.cfg, version, nil)
	rt.resolveLLM()
	t.Cleanup(func() { cancel(); rt.workers.Wait() })
	return rt
}

func TestFleetAdvisorOnlySleepsWhenMonitoringCanWakeIt(t *testing.T) {
	state, _, _ := metaLifecycleFixture(t)
	prepareMetaGlobals(t)
	cfg.Advisor.Enabled = false
	cfg.LLM.Enabled = false
	cfg.Databases = []config.DatabaseConfig{
		reloadDatabaseConfig(t, "managed-a", testdb.SkipUnlessLive(t)),
	}
	rt := featureTestRuntime(t, state.Pool, detectPGVersion(state.Pool), true)
	if rt.newAdvisor() != nil {
		t.Fatal("disabled static advisor retained an owner")
	}
	configController = config.NewConfigController(cfg, nil, &config.MonitorSettings{})
	adv := rt.newAdvisor()
	report, ok := adv.(interface{ LastEvaluatedCategories() []string })
	if !ok {
		t.Fatal("a monitored advisor cannot follow live changes")
	}
	ctx := context.Background()
	if rows, err := adv.Analyze(ctx); err != nil || len(rows) != 0 ||
		!slices.Equal(report.LastEvaluatedCategories(), []string{"advisor_degraded"}) {
		t.Fatalf("disabled advisor should only retire its degraded warning, rows %d, err %v",
			len(rows), err)
	}
	next := configController.Desired().Config
	next.Advisor.Enabled = true
	applied, err := configController.Apply(ctx, 1, next)
	if err != nil || applied.ComponentStatus[config.MonitoringOwner] != "applied" {
		t.Fatalf("monitoring did not apply advisor setting: %v", err)
	}
	if rows, err := adv.Analyze(ctx); err != nil || len(rows) != 0 ||
		len(report.LastEvaluatedCategories()) != 0 {
		t.Fatalf("re-enabled without a model should skip, rows %d, err %v", len(rows), err)
	}
}

func TestFleetBudgetIsolatedAndDisableClearsPriorOwner(t *testing.T) {
	prepareMetaGlobals(t)
	cfg.LLM.FleetTokenBudgetDaily = 100
	initializeFleetBudget([]string{"one", "two"})
	one, two := dbBudget{fleetLLMBudget, "one"}, dbBudget{fleetLLMBudget, "two"}
	if !one.CanSpend(40) || !two.CanSpend(40) {
		t.Fatal("fresh per-database allowance unavailable")
	}
	one.Spend(40)
	if one.CanSpend(20) || !two.CanSpend(40) {
		t.Fatal("one database spending leaked into another database allowance")
	}
	cfg.LLM.FleetTokenBudgetDaily = 0
	initializeFleetBudget(nil)
	if fleetLLMBudget != nil {
		t.Fatal("disabled budget retained previous owner")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resetFleetBudgetDaily(ctx, one.b)
}
