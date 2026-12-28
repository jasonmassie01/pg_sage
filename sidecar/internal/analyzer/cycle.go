package analyzer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/findingcat"
)

// queryRuleNames are the snapshot rules that read pg_stat_statements and
// are skipped for a cycle in which the statistics were reset.
var queryRuleNames = map[string]bool{
	"slow_queries":    true,
	"high_plan_time":  true,
	"high_total_time": true,
}

func (a *Analyzer) cycle(ctx context.Context) error {
	// An out-of-cycle run (RunOutOfCycle) never overlaps a cycle.
	a.cycleMu.Lock()
	defer a.cycleMu.Unlock()
	a.monitoring.Refresh()
	latest, adjacent := a.collector.SnapshotPair()
	if latest == nil {
		a.logFn("DEBUG", "analyzer: no snapshot yet, skipping")
		return a.holdSubscriptionCycle(ctx, errNoSnapshot)
	}
	current, previous := a.analysisWindow(latest)
	if current == nil {
		return a.holdSubscriptionCycle(ctx, errStaleSnapshot)
	}
	near := a.rcaBaseline(adjacent)
	excluded := a.excludeFactSchemas(ctx, current, previous, near)
	a.eval = newCycleEval()
	a.loadCycleInputs(ctx, current)
	// Skip query-based rules when pg_stat_statements was reset.
	skipQueryRules := current.StatsReset
	if skipQueryRules {
		a.logFn("WARN", "stats reset detected, skipping query rules")
	}

	all := a.runSnapshotRules(current, previous, skipQueryRules)
	all = append(all, a.runDatabaseRules(ctx, current, previous, skipQueryRules)...)
	all = append(all, a.runSeqScanWatchdog(current, previous, all)...)
	all = append(all, a.runProducers(ctx, current, previous)...)
	all = append(all, a.runLateChecks(ctx)...)
	all = append(append(all, a.checkSageFootprint(ctx, current)...), a.checkSelfCost(ctx, current.System.DBSizeBytes)...)
	all = a.applyDisabledRules(append(all, a.runCustomChecks(ctx)...))
	all = a.deriveFindings(ctx, current, all, excluded)
	// RCA keeps the shorter collector measurement for live events.
	if a.rcaEngine != nil {
		sample := *current
		sample.System.Interval = latest.System.Interval
		sample.StatsReset = latest.StatsReset
		a.runRCA(ctx, &sample, near, all)
	}

	// Deduplicate conflicting findings across advisors.
	all = DeduplicateFindings(all, computeIOUtilPct(current, previous), a.logFn)
	all = prioritize(annotateReloptionOverrides(all, current))
	// A bounded query list cannot prove absent queries stopped spilling.
	// Temp spills clear only on a new, observed, zero-spill execution.
	a.finishTempSpillCycle(ctx, current, previous, all)
	err := a.finalizeCycle(ctx, all, a.eval.resolvable(all))
	a.saveUnusedClock(ctx)
	return errors.Join(err, a.recordReviewReceipts(ctx, err))
}

// Analyze changes since the last actual analysis, even if many shorter
// collector cycles ran in between. Keep shared snapshots immutable.
func (a *Analyzer) analysisWindow(latest *collector.Snapshot) (current, base *collector.Snapshot) {
	previous := a.lastAnalyzed
	if !a.claimFreshSnapshot(latest) {
		return nil, nil
	}
	current, base = snapshotForAnalysis(latest), snapshotForAnalysis(previous)
	current.System.Interval = collector.IntervalBetween(previous, latest)
	filterSchemaExclusions(current)
	if base != nil {
		filterSchemaExclusions(base)
		if !base.StatsEpoch.IsZero() && !current.StatsEpoch.IsZero() &&
			!base.StatsEpoch.Equal(current.StatsEpoch) {
			current.StatsReset = true
		}
	}
	return current, base
}

func (a *Analyzer) rcaBaseline(adjacent *collector.Snapshot) *collector.Snapshot {
	if a.rcaEngine == nil || adjacent == nil {
		return nil
	}
	s := snapshotForAnalysis(adjacent)
	filterSchemaExclusions(s)
	return s
}

// deriveFindings applies the steps that turn findings into derived ones
// (app_managed_index, clone_schemas), then the fact filter. The rule pack
// runs again last: a derived category made after the first pass may itself
// be disabled (market-11), and must be dropped like any other, or it would
// reopen every cycle only to be resolved as rule_disabled.
func (a *Analyzer) deriveFindings(ctx context.Context, current *collector.Snapshot,
	all []Finding, excluded []string) []Finding {
	all = a.applyAppManaged(ctx, all)
	all = a.applyFactFilter(ctx, all, excluded)
	if current.Available("tables") && len(current.Tables) > 0 {
		all = collapseCloneSchemas(current, all, a.cloneSignals(ctx))
		a.eval.evaluated(CategoryCloneSchemas)
	}
	return a.applyDisabledRules(dropNonWorkloadFindings(all))
}

// loadCycleInputs reads the state the rules need besides the snapshot:
// recently created indexes (cooldown), the stats epoch, index builds and
// the persisted unused_index clock (after the epoch, which it needs). The
// snapshot's collection time is the cycle's evidence time (rules-06).
func (a *Analyzer) loadCycleInputs(ctx context.Context, current *collector.Snapshot) {
	a.eval.collectedAt = current.CollectedAt
	a.loadRecentlyCreatedIndexes(ctx)
	a.loadCycleCatalogState(ctx)
	a.loadExtensionState(ctx)
	a.prepareUnusedClock(ctx, current)
	a.prepareSubscriptions(ctx, current)
}

// claimFreshSnapshot reports whether latest is newer than the snapshot the
// previous cycle analyzed, and records it as analyzed. When collection has
// failed since then, the collector still returns the old snapshot; running
// the cycle on it again would refresh finding occurrence counts and
// last_seen, count RCA cycles and feed LLM producers from stale evidence,
// so the whole cycle is skipped until fresh evidence arrives.
func (a *Analyzer) claimFreshSnapshot(latest *collector.Snapshot) bool {
	stale := latest == a.lastAnalyzed ||
		(!latest.CollectedAt.IsZero() && !a.lastAnalyzedAt.IsZero() &&
			!latest.CollectedAt.After(a.lastAnalyzedAt))
	if stale {
		a.logFn("WARN", "analyzer: snapshot collected at %s was already "+
			"analyzed; no fresh evidence from the collector, skipping cycle",
			latest.CollectedAt.Format(time.RFC3339Nano))
		return false
	}
	a.lastAnalyzed = latest
	a.lastAnalyzedAt = latest.CollectedAt
	return true
}

// runSnapshotRules runs every registered snapshot-based rule.
func (a *Analyzer) runSnapshotRules(
	current, previous *collector.Snapshot, skipQueryRules bool,
) []Finding {
	var out []Finding
	for _, rule := range AllRules {
		if a.ruleDisabled(rule) {
			continue // resolved as rule_disabled, not failed (market-11)
		}
		if subscriptionCategory(rule.Name) && a.eval.hasFailed(rule.Name) {
			continue
		}
		if rule.Name == "checkpoint_pressure" && a.extras != nil {
			out = append(out, a.checkpointEvidence(current)...)
			continue
		}
		if a.holdMissingEvidence(rule, current) {
			continue
		}
		if rule.Name == "autovacuum_tuning" && current.System.Safety != nil &&
			!hasRelationInterval(current, previous) {
			a.eval.missing("learning", rule.Categories...)
			continue
		}
		skip := skipQueryRules && queryRuleNames[rule.Name]
		if skip || (rule.Needs != nil && !rule.Needs(current, previous)) {
			a.eval.fail(rule.Categories...)
		}
		if skip {
			continue
		}
		// The two-cycle invalid-index rule can withhold a finding during
		// warmup/build uncertainty; that absence is not proof of clearance.
		if rule.Name == "invalid_indexes" && !invalidIndexResolutionReady(current, a.extras) {
			a.eval.missing("learning", "invalid_index")
		}
		a.eval.evaluated(rule.Categories...)
		got := rule.Fn(current, previous, a.currentConfig(), a.extras)
		out = append(out, got...)
		a.holdUndecided(rule, current, previous, got)
	}
	return out
}

// holdUndecided keeps or fails the categories a rule ran on but could not
// decide this cycle, so their open findings are not resolved on no verdict.
func (a *Analyzer) holdUndecided(
	rule RuleSpec, current, previous *collector.Snapshot, got []Finding,
) {
	if rule.Name == "slow_queries" && hasQueryInterval(current, previous) {
		// An idle or thin interval is no verdict (rules-05).
		a.eval.keep("slow_query",
			undecidedQueries(current, previous, slowQueryMinCalls(a.currentConfig()))...)
	}
	if rule.Name == "unused_indexes" {
		// The zero-scan clock's restart warmup and holds (rules-04).
		a.holdUnusedFindings(current, previous, got)
	}
	if rule.Name == "index_bloat" {
		// An index read without an estimate is no verdict (rules-13).
		a.eval.keep("index_bloat", current.IndexBloatUnknown...)
	}
	if rule.Name == "inactive_slots" && a.extras != nil && a.extras.InactiveSlotPending {
		a.eval.fail("inactive_slot")
	}
	if rule.Name == "wal_archive_failing" && !archiverDeferred(a.extras) &&
		archiverStillFailing(current) {
		// No success since the last failure: no verdict of recovery.
		a.eval.keep(categoryWALArchiveFailing, archiverIdentity)
	}
	for category, idents := range a.extras.takeUndecided() {
		a.eval.keep(category, idents...)
	}
}

// runDatabaseRules runs rules that need their own catalog/sage queries.
// Each check marks its category failed on a query error (evalFail).
func (a *Analyzer) runDatabaseRules(
	ctx context.Context,
	current, previous *collector.Snapshot,
	skipQueryRules bool,
) []Finding {
	// Before query_regression, which reads the active statement buckets.
	out := a.runWorkloadAnomaly(ctx, current, previous)
	out = append(out, a.checkXIDWraparound(ctx)...)
	out = append(out, a.checkConnectionLeaks(ctx)...)
	a.eval.evaluated("xid_wraparound", "connection_leak")
	if skipQueryRules {
		a.eval.fail("query_regression", "sort_without_index", "plan_regression",
			categoryPlanFlip)
		return out
	}
	out = append(out, a.runQueryRegression(ctx, current, previous)...)
	out = append(out, a.checkSortWithoutIndex(ctx)...)
	pairs, pairsRead := a.loadPlanPairs(ctx)
	planDiff := rulePlanRegression(pairs)
	flips := a.checkPlanFlips(ctx, pairs, pairsRead)
	// Enrich plan regressions with a plain-English "why did the plan
	// change" narrative when the LLM narrator is attached (C6).
	if a.planNarrator != nil && len(planDiff) > 0 {
		planDiff = a.planNarrator.Narrate(ctx, planDiff)
	}
	a.eval.evaluated("query_regression", "sort_without_index", "plan_regression")
	return append(append(out, planDiff...), flips...)
}

// runSeqScanWatchdog skips tables already flagged by the missing-FK rule
// and records the flagged tables for the index floor. Without a
// table-counter interval (no previous snapshot, a moved stats epoch)
// seq_scan_heavy is not evaluated, so its open findings stay open; tables
// with no interval of their own are kept open (rules-10).
func (a *Analyzer) runSeqScanWatchdog(
	current, previous *collector.Snapshot, prior []Finding,
) []Finding {
	if len(current.Tables) == 0 || !hasRelationInterval(current, previous) {
		a.eval.fail("seq_scan_heavy")
	}
	a.eval.evaluated("seq_scan_heavy")
	a.eval.keep("seq_scan_heavy", seqScanUndecided(current, previous)...)
	out := ruleSeqScanWatchdog(current, previous, a.currentConfig(), nil)
	a.eval.seqHeavy = seqHeavyTables(current, out)
	// Keep other workload columns eligible for measurement even if an FK needs help.
	covered := missingFKTables(prior)
	visible := out[:0]
	for _, f := range out {
		if !covered[f.ObjectIdentifier] {
			visible = append(visible, f)
		}
	}
	return visible
}

// missingFKTables returns the identifiers already flagged by the missing
// FK index rule so the seq-scan watchdog does not double-flag them.
func missingFKTables(findings []Finding) map[string]bool {
	out := make(map[string]bool)
	for _, f := range findings {
		if f.Category == "missing_fk_index" {
			// Identifier is "schema.table(cols)"; the watchdog keys on
			// "schema.table".
			table, _, _ := strings.Cut(f.ObjectIdentifier, "(")
			out[table] = true
		}
	}
	return out
}

// runProducers runs the tuning agent (or, when it is inactive, the index
// floor), advisor, forecaster and tuner.
// Tables with fresh or still-open index recommendations are deferred so
// the tuner does not install a hint that a pending index would obsolete.
func (a *Analyzer) runProducers(
	ctx context.Context, current, previous *collector.Snapshot,
) []Finding {
	deferredTables := make(map[string]bool)
	tuned := a.runTuning(ctx, current, previous)
	floor := a.runIndexFloor(ctx, current, tuned)
	out := append(tuned.Findings, floor...)
	for _, t := range append(tuned.IndexTables, findingTables(floor)...) {
		if c := canonicalTable(t); c != "" {
			deferredTables[c] = true
		}
	}
	for _, t := range a.openIndexRecommendationTables(ctx) {
		deferredTables[t] = true
	}
	out = append(out, a.runAdvisorAndForecaster(ctx)...)
	if a.tuner != nil {
		tunerFindings, err := a.tuner.Tune(ctx, deferredTables)
		if err != nil {
			a.logFn("WARN", "analyzer: tuner: %v", err)
		} else {
			out = append(out, tunerFindings...)
		}
	}
	return out
}

func (a *Analyzer) runAdvisorAndForecaster(ctx context.Context) []Finding {
	var out []Finding
	if a.advisor != nil {
		advFindings, err := a.advisor.Analyze(ctx)
		if a.producerReport("advisor", a.advisor, err) {
			out = append(out, advFindings...)
		}
	}
	if a.forecaster != nil {
		fcFindings, err := a.forecaster.Forecast(ctx)
		if a.producerReport("forecaster", a.forecaster, err) {
			out = append(out, fcFindings...)
		}
	}
	return out
}

// A producer may only certify categories that it owns. Incomplete reads
// veto both a successful receipt and resolution of existing findings.
func (a *Analyzer) producerReport(name string, producer any, err error) bool {
	if err != nil {
		a.logFn("WARN", "analyzer: %s: %v", name, err)
		for _, c := range findingcat.All() {
			if !c.Prefix && c.Producer == name {
				a.eval.fail(c.Name)
			}
		}
		return false
	}
	record := func(categories []string, mark func(...string)) {
		for _, category := range categories {
			if c, ok := findingcat.Lookup(category); ok && c.Producer == name {
				mark(category)
			}
		}
	}
	if r, ok := producer.(EvaluatedCategoryReporter); ok {
		record(r.LastEvaluatedCategories(), a.eval.evaluated)
	}
	if r, ok := producer.(IncompleteCategoryReporter); ok {
		record(r.LastIncompleteCategories(), a.eval.fail)
	}
	return true
}

// runLateChecks runs checks that must observe this cycle's tuner output
// (work_mem promotion) plus extension drift, lock chains and detectors.
func (a *Analyzer) runLateChecks(ctx context.Context) []Finding {
	out := a.checkWorkMemPromotion(ctx)
	if a.pool != nil && a.currentConfig().Analyzer.WorkMemPromotionThreshold > 0 {
		a.eval.evaluated("work_mem_promotion")
	}
	out = append(out, a.checkExtensionDrift(ctx)...)
	a.eval.evaluated("extension_drift")
	if a.currentConfig().Analyzer.LockChain.Enabled {
		chains, err := ProbeLockChains(ctx, a.pool, a.currentConfig(), a.lockObs)
		a.eval.evaluated("lock_chain")
		if err != nil {
			a.eval.fail("lock_chain")
			a.logFn("WARN", "analyzer: lock chains: %v", err)
		} else {
			out = append(out, chains...)
		}
	}
	return append(out, a.runSupplementalDetectors(ctx)...)
}

// A shared monitor can run again before a separate "last evaluated" read.
// Prefer the categories returned with the findings from this exact call.
func detectEvaluated(ctx context.Context, d SupplementalDetector, eval *cycleEval) (
	[]Finding, []string, error) {
	if scoped, ok := d.(interface {
		DetectObserved(context.Context) ([]Finding, map[string][]string, error)
	}); ok {
		findings, observed, err := scoped.DetectObserved(ctx)
		if err != nil {
			return nil, nil, err
		}
		var evaluated []string
		for category, ids := range observed {
			eval.observeIdentities(category, ids...)
			evaluated = append(evaluated, category)
		}
		for _, f := range findings {
			if _, complete := observed[f.Category]; !complete {
				eval.fail(f.Category)
			}
		}
		return findings, evaluated, nil
	}
	if paired, ok := d.(interface {
		DetectEvaluated(context.Context) ([]Finding, []string, error)
	}); ok {
		return paired.DetectEvaluated(ctx)
	}
	findings, err := d.Detect(ctx)
	if r, ok := d.(EvaluatedCategoryReporter); err == nil && ok {
		return findings, r.LastEvaluatedCategories(), nil
	}
	return findings, nil, err
}

// runSupplementalDetectors runs the attached detectors. A detector that
// reports the categories its run evaluated (EvaluatedCategoryReporter, as
// the agent posture monitor does) lets their cleared findings resolve; a
// detector that failed evaluated nothing, and one that reports incomplete
// categories (IncompleteCategoryReporter) keeps their open findings.
func (a *Analyzer) runSupplementalDetectors(ctx context.Context) []Finding {
	var out []Finding
	for _, detector := range a.detectors {
		findings, evaluated, err := detectEvaluated(ctx, detector, a.eval)
		if err != nil {
			a.logFn("WARN", "analyzer: supplemental detector: %v", err)
			continue
		}
		a.eval.evaluated(evaluated...)
		if r, ok := detector.(IncompleteCategoryReporter); ok {
			a.eval.fail(r.LastIncompleteCategories()...)
		}
		out = append(out, findings...)
	}
	return out
}

// runRCA feeds this cycle's lock-chain findings into the RCA engine.
func (a *Analyzer) runRCA(
	ctx context.Context,
	current, previous *collector.Snapshot,
	findings []Finding,
) {
	if a.rcaEngine == nil {
		return
	}
	var lockChains []Finding
	for _, f := range findings {
		if f.Category == "lock_chain" {
			lockChains = append(lockChains, f)
		}
	}
	a.rcaEngine.Analyze(current, previous, a.currentConfig(), lockChains)
	if err := a.rcaEngine.PersistIncidents(ctx, a.pool); err != nil {
		a.logFn("WARN", "analyzer: rca persist: %v", err)
	}
}
