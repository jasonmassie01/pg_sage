package retention

import (
	"fmt"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/partition"
	"github.com/pg-sage/sidecar/internal/sre"
)

// purgeRule deletes rows of sage.<table> whose timeCol is older than
// days. extra is a constant SQL predicate (never user input) that keeps
// rows which must survive, e.g. parents of NOT NULL references; it names
// the row being purged by the table's name. batch bounds one statement
// (default batchSize). partitioned names a table partitioned by day: expired days
// are dropped, rows are deleted only from its history and default partitions.
type purgeRule struct {
	table       string
	timeCol     string
	days        int
	extra       string
	batch       int
	oldestFirst bool // pressure trims the oldest eligible plans or rolled-up hours first
	partitioned *partition.Table
	// sweepCol, when set, makes the rule swept (sweep.go): an incremental
	// pass reads only rows with sweepCol at or after its floor.
	sweepCol string
	// Only the two unswept receipt rules can bind a minimum lifetime in minutes.
	analyzeMinutes int
	// inHistory marks a table that lives where the database's history
	// lives (histstore): in meta mode the history store's cleaner runs it
	// too, on every database's rows at once.
	inHistory bool
}

// Keep predicates for parents referenced by NOT NULL foreign keys. The
// value ledger (incident_avoided) is evidence of prevented incidents and
// keeps its action/decision/verification; active leases keep decisions.
// Credited actions (verified success with toil credit) are pg_sage's
// evidence of worth, so they and the verification that earned the credit
// are never purged (D3); uncredited and rolled-back rows still age out.
// keepSnapshotBases keeps a snapshot row while a row collected at or after
// from (an SQL expression) is built on it: a delta is only readable with
// its base, and a base may itself be a checkpoint on a keyframe (the
// writer's chains are at most two deep). A base used only by rows before
// from goes with them.
func keepSnapshotBases(from string) string {
	return `AND NOT EXISTS (SELECT 1 FROM sage.snapshots d
	                   WHERE d.base_id = snapshots.id
	                   AND (d.collected_at >= ` + from + `
	                        OR EXISTS (SELECT 1 FROM sage.snapshots d2
	                                   WHERE d2.base_id = d.id
	                                   AND d2.collected_at >= ` + from + `)))`
}

// keepSnapshotKeyframe keeps the bases of retained snapshots; $1 is the
// retention in days.
var keepSnapshotKeyframe = keepSnapshotBases("now() - make_interval(days => $1)")

const (
	// Maintenance retains its exact action and audit dependencies while its
	// SRE ledger exists. The bridge requires a colocated coordination/target
	// binding; integer IDs must not be compared across monitored databases.
	// JSON IDs are compared as text so malformed data cannot break a purge.
	keepActionLog = `AND NOT (action_log.outcome = 'success'
	                   AND action_log.toil_minutes_saved IS NOT NULL)
	    AND NOT EXISTS (SELECT 1 FROM sage.incident_avoided ia
	                   WHERE ia.action_log_id = action_log.id)
	    AND NOT EXISTS (SELECT 1 FROM sage.recommendation r
	                   WHERE r.action_log_id = action_log.id
	                   AND r.state IN ('applied', 'verifying', 'failed'))
	    AND NOT EXISTS (SELECT 1 FROM sage.action_log al
	                   WHERE al.id = action_log.id
	                     AND EXISTS (SELECT 1 FROM sage.sre_maintenance_proposals p
	                         WHERE ` + sre.MaintenanceActionLink + ` OFFSET 0)
	                   OFFSET 0)`
	// Only terminal recommendations age out; their revisions and history
	// go with them (ON DELETE CASCADE). Live ones are kept however old.
	keepRecommendation = `AND state IN ('verified', 'reverted', 'inconclusive',
	                   'superseded', 'abandoned')`
	// OFFSET 0 keeps a keep check on a large table a correlated index probe
	// per candidate (a subplan): as an anti join, the generic plan of a
	// purge with many candidates hashed all of sage.action_log or
	// sage.verification on every run (perf gate, perf-selfexcl).
	keepVerification = `AND verdict NOT IN ('pending', 'extended')
	    AND NOT EXISTS (SELECT 1 FROM sage.incident_avoided ia
	                   WHERE ia.verification_id = verification.id)
	    AND NOT EXISTS (SELECT 1 FROM sage.action_log al
	                   WHERE al.id = verification.action_log_id
	                   AND al.outcome = 'success'
	                   AND al.toil_minutes_saved IS NOT NULL OFFSET 0)
	    AND NOT EXISTS (SELECT 1 FROM sage.action_log al
	                   WHERE (al.id = verification.action_log_id
	                          OR al.verification_id = verification.id)
	                     AND EXISTS (SELECT 1 FROM sage.sre_maintenance_proposals p
	                         WHERE ` + sre.MaintenanceActionLink + ` OFFSET 0)
	                   OFFSET 0)`
	keepDecision = `AND (deadline_hard_at IS NULL OR deadline_hard_at < now()
	                   OR resolved_at IS NOT NULL)
	    AND NOT EXISTS (SELECT 1 FROM sage.verification v WHERE v.decision_id = decision.id
	                   OFFSET 0)
	    AND NOT EXISTS (SELECT 1 FROM sage.change_lease cl WHERE cl.decision_id = decision.id)
	    AND NOT EXISTS (SELECT 1 FROM sage.incident_avoided ia
	                   WHERE ia.decision_id = decision.id)
	    AND NOT EXISTS (SELECT 1 FROM sage.action_log al
	                   WHERE al.decision_id = decision.id
	                     AND EXISTS (SELECT 1 FROM sage.sre_maintenance_proposals p
	                         WHERE ` + sre.MaintenanceActionLink + ` OFFSET 0)
	                   OFFSET 0)`
	// Non-execute decisions (withheld gate verdicts, schema guard
	// observations) are facts about candidates, not the record of a change:
	// they age out on decisions_days from when they were last seen. A row an
	// action, a verification, a lease or a value record points at is kept,
	// and so is a schema guard retention dry run (the evidence that
	// authorizes its later deletes); those age with the actions. The
	// created_at bound (implied by the window) lets the purge use
	// idx_decision_created.
	keepWithheldDecision = `AND verdict <> 'execute'
	    AND created_at < now() - make_interval(days => $1)
	    AND NOT (feature = 'schema_guard'
	             AND evidence->>'disposition' IS NOT DISTINCT FROM 'dry_run')
	    AND NOT EXISTS (SELECT 1 FROM sage.action_log al
	                   WHERE al.decision_id = decision.id) ` + keepDecision
	// Stored bench and game-day reports age out unless one is the evidence
	// of a current ledger level or a pending promotion (any "id" in that
	// evidence), or the newest report of a family for its source and
	// database: what LatestBench and the game-day evidence read (M7).
	keepEvalRun = `AND NOT EXISTS (SELECT 1 FROM sage.sre_family_autonomy a
	                   WHERE a.deployment_id = sre_eval_runs.deployment_id
	                   AND jsonb_path_exists(a.evidence, 'lax $.**.id ? (@ == $rid)',
	                       jsonb_build_object('rid', sre_eval_runs.id::text)))
	    AND NOT EXISTS (SELECT 1 FROM sage.sre_autonomy_proposals p
	                   WHERE p.deployment_id = sre_eval_runs.deployment_id
	                   AND p.status = 'pending'
	                   AND jsonb_path_exists(p.evidence, 'lax $.**.id ? (@ == $rid)',
	                       jsonb_build_object('rid', sre_eval_runs.id::text)))
	    AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(sre_eval_runs.cells) c
	                   WHERE NOT EXISTS (SELECT 1 FROM sage.sre_eval_runs n
	                       WHERE n.deployment_id = sre_eval_runs.deployment_id
	                       AND n.source = sre_eval_runs.source
	                       AND n.database_name IS NOT DISTINCT FROM
	                           sre_eval_runs.database_name
	                       AND (n.generated_at, n.ingested_at, n.id) >
	                           (sre_eval_runs.generated_at, sre_eval_runs.ingested_at,
	                            sre_eval_runs.id)
	                       AND n.cells @> jsonb_build_array(
	                           jsonb_build_object('family', c->'family'))))`
	// The approval queue: pending, approved and retrying (failed, not yet
	// expired) proposals stay however old; decided ones age out unless an
	// action log, a decision or an SRE proposal still points at them.
	keepActionQueue = `AND (status IN ('rejected', 'expired', 'executed')
	         OR (status = 'failed' AND (expires_at IS NULL OR expires_at < now())))
	    AND NOT EXISTS (SELECT 1 FROM sage.action_log al
	                   WHERE al.id = action_queue.action_log_id)
	    AND NOT EXISTS (SELECT 1 FROM sage.decision d WHERE d.queue_id = action_queue.id)
	    AND NOT EXISTS (SELECT 1 FROM sage.sre_action_proposals p
	                   WHERE p.queue_id = action_queue.id)
	    AND NOT EXISTS (SELECT 1 FROM sage.sre_maintenance_proposals p
	                   WHERE action_queue.identity_key = 'sre_maintenance:' || p.id::text
	                   OFFSET 0)`
)

// purgeRules lists every sage time-series and its retention window
// (G7-B12, G4-B26). Order matters only for NOT NULL children, which are
// purged before their parents (verification and change_lease before
// decision), and for references kept by a keep predicate (decision before
// action_queue). Nullable references are ON DELETE SET NULL (schema
// migration), so the other purges cannot block each other.
// verifierBacktestRule keeps a year of verifier back-tests (lab-02):
// verify.method auto reads only the newest, and only within 35 days.
var verifierBacktestRule = purgeRule{table: "verifier_backtest", timeCol: "ran_at",
	days: 365}

// restoreDrillsRule keeps 400 days of restore drills (drill-01a): a year
// of monthly drills with their measured RTO and RPO, for review and audit.
var restoreDrillsRule = purgeRule{table: "restore_drills", timeCol: "finished_at",
	days: 400}

// reviewRunRule keeps 400 days of grade runs (review-01a): a year of
// daily grades for the trend; the dimension rows go with their run by
// ON DELETE CASCADE. A running row is never purged (the reaper ends it).
var reviewRunRule = purgeRule{table: "review_run", timeCol: "started_at", days: 400,
	extra: "AND status <> 'running'"}

// reviewTriggerRule keeps 400 days of done review triggers (review-04a),
// as long as their runs; a waiting or claimed trigger is never purged.
var reviewTriggerRule = purgeRule{table: "review_trigger", timeCol: "fired_at", days: 400,
	extra: "AND state IN ('consumed', 'coalesced')"}

// reviewFleetPassRule keeps 400 days of finished fleet passes (review-04b),
// as long as the review runs; their member rows go with them by ON DELETE
// CASCADE. A running pass is never purged.
var reviewFleetPassRule = purgeRule{table: "review_fleet_pass", timeCol: "started_at",
	days: 400, extra: "AND status <> 'running'"}

// pressureJobsRule ages a backfill job out 90 days after it expired
// (guard-01b): an active job is never purged, and a quarter of history
// keeps the weekly count of registered jobs.
var pressureJobsRule = purgeRule{table: "pressure_jobs", timeCol: "expires_at", days: 90}

// Keep both halves of the receipt needed after a restart. CREATE STATISTICS
// runs ANALYZE in its transaction and dropping that object does not undo ANALYZE.
// Keep the ordinary day-only statement when it already covers the cooldown.
// Allow a calendar day of margin for time zone changes. At the boundary,
// compare both windows in PostgreSQL without rounding minutes up to days.
func receiptPurgeRules(cfg *config.Config) (purgeRule, purgeRule) {
	days, minutes := cfg.Retention.ActionsDays, cfg.Tuner.AnalyzeCooldownMinutes
	attempt := purgeRule{table: "execution_attempt", timeCol: "settled_at", days: days,
		extra: "AND state IN ('recorded','failed')"}
	action := purgeRule{table: "action_log", timeCol: "executed_at", days: days,
		extra: keepActionLog}
	if days <= 0 || minutes <= 0 || days > minutes/(24*60)+1 {
		return attempt, action
	}
	attempt.analyzeMinutes, action.analyzeMinutes = minutes, minutes
	attempt.extra += ` AND (settled_at < now()-make_interval(mins => $2)
   OR state='failed' OR NOT (pre_state ? 'analyze_admission'
   OR pre_state#>'{effect_target,statistics}' IS NOT NULL))`
	action.extra += ` AND (executed_at < now()-make_interval(mins => $2)
   OR outcome='failed' OR action_type NOT IN ('analyze','create_statistics'))`
	return attempt, action
}

func purgeRules(cfg *config.Config) []purgeRule {
	r := cfg.Retention
	rules := collectionPurgeRules(r)
	rules = append(rules, operationPurgeRules(cfg)...)
	rules = append(rules, historyPurgeRules(cfg)...)
	rules = append(append(rules, rollupPurgeRules(r)...), verifierBacktestRule,
		restoreDrillsRule, reviewRunRule, reviewTriggerRule, reviewFleetPassRule,
		pressureJobsRule, reviewForecastRule, reviewGateRule)
	return append(rules, planPurgeRule(r))
}

func collectionPurgeRules(r config.RetentionConfig) []purgeRule {
	return []purgeRule{
		{table: "snapshots", timeCol: "collected_at", days: r.SnapshotsDays,
			extra: keepSnapshotKeyframe, batch: snapshotBatchSize,
			partitioned: &partition.Snapshots},
		{table: "query_store", timeCol: "captured_at", days: r.QueryStoreDays,
			partitioned: &partition.QueryStore},
		{table: "health_history", timeCol: "recorded_at", days: r.SnapshotsDays},
		// Resolved findings age from their resolution (perf storage phase:
		// last_seen is refreshed every cycle and may not be indexed).
		{table: "findings", timeCol: "resolved_at", days: r.FindingsDays,
			extra: `AND status = 'resolved'
		    AND NOT EXISTS (SELECT 1 FROM sage.sre_maintenance_proposals p
		                   WHERE findings.category = 'sre_maintenance'
		                     AND findings.object_identifier = 'sre_maintenance:' || p.id::text
		                     AND p.proposal->>'finding_id' = findings.id::text OFFSET 0)`},
		{table: "briefings", timeCol: "generated_at", days: r.FindingsDays},
		// Remembered what-if rejections age from their last measurement.
		{table: "optimizer_rejection", timeCol: "measured_at", days: r.FindingsDays},
		{table: "tuning_budget_day", timeCol: "updated_at", days: r.FindingsDays},
		// workload budgets (market-08): the warn-mode ledger and proposal
		// evidence age by their UTC day, which is indexed: updated_at moves on
		// every upsert and may not be (HOT updates).
		{table: "budget_shadow", timeCol: "day", days: r.FindingsDays},
		{table: "workload_role_daily", timeCol: "day", days: r.FindingsDays},
	}
}

func operationPurgeRules(cfg *config.Config) []purgeRule {
	r := cfg.Retention
	attempt, action := receiptPurgeRules(cfg)
	return []purgeRule{
		{table: "alert_log", timeCol: "sent_at", days: r.ActionsDays},
		{table: "notification_log", timeCol: "sent_at", days: r.ActionsDays},
		// Approval cards age from their follow-up (open cards are closed by the
		// follow-up worker after 14 days).
		{table: "approval_card_deliveries", timeCol: "followed_up_at", days: r.ActionsDays},
		attempt, action,
		{table: "verification", timeCol: "created_at", days: r.ActionsDays,
			extra: keepVerification},
		{table: "change_lease", timeCol: "acquired_at", days: r.ActionsDays,
			extra: "AND state <> 'active'"},
		// A request still waiting for its turn is kept, however old.
		{table: "lease_queue", timeCol: "enqueued_at", days: r.ActionsDays,
			extra: "AND state <> 'waiting'"},
		// Index replacements (roadmap 2.3): a step to resume or a watch in
		// progress is kept, however old.
		{table: "index_replace", timeCol: "updated_at", days: r.ActionsDays,
			extra: "AND state IN ('completed', 'create_failed', 'drop_failed', " +
				"'rolled_back', 'rollback_failed', 'old_restored') " +
				"AND verify_phase IN ('none', 'done')"},
		{table: "decision", timeCol: "created_at", days: r.ActionsDays, extra: keepDecision},
		// Withheld verdicts age from when they were last seen (perf audit F1).
		{table: "decision", timeCol: "COALESCE(last_seen_at, created_at)",
			days: r.DecisionsDays, extra: keepWithheldDecision, sweepCol: "created_at"},
		{table: "action_queue", timeCol: "proposed_at", days: r.ActionsDays,
			extra: keepActionQueue},
		{table: "recommendation", timeCol: "updated_at", days: r.ActionsDays,
			extra: keepRecommendation},
		{table: "retention_run", timeCol: "created_at", days: r.ActionsDays},
		{table: "admission_withheld", timeCol: "last_seen_at", days: r.ActionsDays},
		// Shadow decisions (roadmap 1.4) age out once scored; a pending one
		// is kept so it can still be scored.
		{table: "shadow_decision", timeCol: "recorded_at", days: r.ActionsDays,
			extra: "AND status <> 'pending'"},
		// Binding facts (roadmap 2.3): only expired ones age out; rejected
		// ones are tombstones an import cannot re-confirm (facts-04).
		{table: "facts", timeCol: "updated_at", days: r.ActionsDays,
			extra: "AND status = 'expired'"},
		{table: "fact_card_deliveries", timeCol: "created_at", days: r.ActionsDays},
		// Plan cards (plan-03b) age from creation like fact cards.
		{table: "plan_card_deliveries", timeCol: "created_at", days: r.ActionsDays},
		// Source-fix reports (MCP v2): a pending one is kept until its
		// verdict is decided; decided ones age out like actions.
		{table: "source_fix", timeCol: "updated_at", days: r.ActionsDays,
			extra: "AND verdict IS NOT NULL"},
	}
}

func historyPurgeRules(cfg *config.Config) []purgeRule {
	r := cfg.Retention
	return []purgeRule{
		// Ask Sage conversations age from their last question; answers
		// cascade. The budget's day rows age on the same window.
		{table: "ask_conversations", timeCol: "updated_at", days: cfg.Ask.RetentionDays},
		{table: "ask_budget_day", timeCol: "day", days: cfg.Ask.RetentionDays},
		// Specialist-contract requests (roadmap phase 3): the audit of what
		// external agents asked; a result post still owed is kept.
		{table: "specialist_requests", timeCol: "created_at", days: r.ActionsDays,
			extra: "AND outbound <> 'pending'"},
		// Managed provider changes (roadmap phase 3): open proposals are
		// kept; decided, applied and superseded ones age from their last change.
		{table: "managed_change_proposals", timeCol: "updated_at", days: r.ActionsDays,
			extra: "AND status NOT IN ('pending', 'approved')"},
		// market-09: provider advice ages from its resolution; open advice is kept.
		{table: "provider_recommendations", timeCol: "resolved_at", days: r.FindingsDays},
		{table: "explain_cache", timeCol: "captured_at", days: r.ExplainsDays},
		// A cached explanation is useless once it expires; a day of grace
		// covers a reader racing the expiry. (created_at, the old key, is
		// reset by every refresh of the cache entry.)
		{table: "explain_results", timeCol: "expires_at", days: explainResultsGrace(r)},
		// The sign-in audit trail (E1) is kept a year by default. Swept on
		// created_at so even the generic plan reads it by index (gate A).
		{table: "auth_audit", timeCol: "created_at", days: r.AuthAuditDays,
			sweepCol: "created_at"},
		// Correlated pgaudit records are audit evidence of actions (E2).
		{table: "guard_pgaudit_events", timeCol: "logged_at", days: r.ActionsDays,
			sweepCol: "logged_at"},
		// The agent_query audit (spec §6.8, §6.17) lives in each monitored
		// database, where this cleaner runs; swept on the (at) index.
		{table: "guard_query_audit", timeCol: "at", days: cfg.Agents.Query.AuditRetentionDays,
			sweepCol: "at"},
		// Used or expired SSO link grants are dead weight once old (D7).
		{table: "user_oidc_link_grants", timeCol: "expires_at", days: r.ActionsDays},
		// Hour-of-week baselines (market-02): baseline.weeks + 1 weeks + slack.
		{table: "baseline_samples", timeCol: "week_start", days: baselineDays(cfg)},
		{table: "sre_eval_runs", timeCol: "ingested_at",
			days: cfg.SRE.Autonomy.ReportRetentionDays, extra: keepEvalRun},
	}
}

// rollupPurgeRules age out the per-query rollup by tier (evid-01b): an
// hourly row after retention.query_rollup_hourly_days (never past the
// snapshots it is rebuilt from), and only once its UTC day is in the daily
// tier; daily rows and the hourly coverage after
// retention.query_rollup_daily_days, so a long window can still state its
// coverage once the hours are gone.
func rollupPurgeRules(r config.RetentionConfig) []purgeRule {
	return []purgeRule{
		{table: "query_rollup_hourly", timeCol: "hour",
			days:  r.EffectiveQueryRollupHourlyDays(),
			extra: keepUnrolledHours(r.QueryRollupDailyDays)},
		{table: "query_rollup_daily", timeCol: "day", days: r.QueryRollupDailyDays},
		{table: "query_rollup_coverage", timeCol: "hour", days: r.QueryRollupDailyDays},
		// A remote pilot can be approved up to its review deadline. Keep a
		// day beyond it for the one-hour verification and settlement, then
		// release the FK before applying the normal pack retention policy.
		{table: "review_pack_hold", timeCol: "expires_at", days: 1, inHistory: true},
		// Stored workload evidence packs (evid-02a) age from their build;
		// a pack is never updated, only deleted. A pack a plan cites is
		// kept (plan-01a).
		{table: "workload_packs", timeCol: "built_at", days: r.WorkloadPacksDays,
			extra: keepCitedPacks(r.ActionsDays), inHistory: true},
	}
}

// keepUnrolledHours keeps an hourly row until its day's daily row exists
// (found on the daily table's unique key): a purge racing the daily roll
// never removes hours the daily tier does not hold yet. A row past the
// daily retention (dailyDays, 0: kept forever) goes without its daily row,
// which that purge removes (dailyDays is a validated integer, never
// text): an unrolled hour is never kept forever, also
// when both windows are equal and the daily row went first.
func keepUnrolledHours(dailyDays int) string {
	past := ""
	if dailyDays > 0 {
		past = fmt.Sprintf(`
	                   OR query_rollup_hourly.hour < now() - make_interval(days => %d)`,
			dailyDays)
	}
	return `AND (EXISTS (SELECT 1 FROM sage.query_rollup_daily d
	                   WHERE COALESCE(d.database_id, 0) =
	                         COALESCE(query_rollup_hourly.database_id, 0)
	                     AND d.queryid = query_rollup_hourly.queryid
	                     AND d.day = (query_rollup_hourly.hour AT TIME ZONE 'UTC')::date)` +
		past + `)`
}

// baselineDays is baseline.weeks + 1 weeks and baselineSlackDays; a zero
// (literal) config keeps the default window.
func baselineDays(cfg *config.Config) int {
	weeks := cfg.Baseline.Weeks
	if weeks <= 0 {
		weeks = config.DefaultBaselineWeeks
	}
	return (weeks+1)*7 + baselineSlackDays
}

// baselineSlackDays keeps the oldest scored week through the last hours of
// the week: week_start is a local Monday date, up to 12 hours behind UTC
// in a western zone, and the purge reads it as midnight of the session
// TimeZone, up to 14 hours ahead of UTC.
const baselineSlackDays = 2

// explainResultsGrace is one day, or 0 (off) with explain retention off.
func explainResultsGrace(r config.RetentionConfig) int {
	if r.ExplainsDays <= 0 {
		return 0
	}
	return 1
}
