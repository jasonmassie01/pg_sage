package retention

import "github.com/pg-sage/sidecar/internal/decommission"

// retentionExemptions documents sage tables with time columns that are
// intentionally NOT purged by age. A new time-series table must be added
// to purgeRules or here (enforced by a test).
var retentionExemptions = mergeExemptions(coreExemptions, fleetLearningExemptions,
	decommissionExemptions, agentEnvClassExemptions, agentGuardExemptions,
	agentGateExemptions, auditChainExemptions, agentKillExemptions, agentGrantExemptions,
	trancheThreeExemptions, planExemptions, trancheFiveExemptions, reviewExemptions,
	sprawlCensusExemptions, upgradeBriefExemptions, trancheSixExemptions, investigationExemptions,
	trancheSevenExemptions)

// agentGuardExemptions: agent identities and their roles are the record of
// truth for who could act (spec §6.4, §6.6); §6.17 sets no age
// retention for them, and retired principals stay for audit.
var agentGuardExemptions = map[string]string{
	"guard_principals": "agent identities, one row per principal; retired " +
		"principals stay as the audit record of who could act",
	"guard_cluster_roles": "current state, one row per principal and cluster; " +
		"retired rows stay with their principal",
	"guard_taint": "taint has no time expiry (GR-05); rows are cleared, never " +
		"aged out, and stay as evidence",
	"guard_public_baseline": "current state: the PUBLIC baseline is replaced " +
		"whole at each preflight",
	"guard_principal_changes": "the two-admin record of a widening agent change " +
		"(agentgov-06), audit evidence; deleted with its principal",
}

// decommissionExemptions: the operator's acknowledgements of the
// decommission inventory are audit evidence (agent governance spec §12).
var decommissionExemptions = map[string]string{
	decommission.AckTable: "decommission acknowledgements (audit), one row per resource",
}

// coreExemptions are the exempt tables of the sage schema proper.
var coreExemptions = map[string]string{
	"subscription_inventory": "one current inventory revision per monitored database",
	"subscription_observation": "one counter checkpoint per subscription OID, " +
		"removed when the analyzer retires that subscription",
	"subscription_notice": "undelivered transitions survive downtime and retries, " +
		"removed when routed or superseded",
	"backup_answer": "current backup policy and reminder, replaced per database",
	"checkup_day":   "daily checkup writer retains 400 UTC days per database",
	"copy_coverage": "upserted observation window per local database",
	"copy_seen": "copy monitor bounds its registry at 200 entries and expires " +
		"inactive copies, preserving unresolved disappearances",
	"copy_retirements": "operator audit trail of intentional copy retirements",
	"advisor_runs": "current state: one row per database and sub-advisor, its " +
		"backoff clock",
	"action_outcome": "deleted with its action (ON DELETE CASCADE, actions_days)",
	"ask_messages":   "deleted with its conversation (ON DELETE CASCADE)",
	"ask_runs":       "deleted with its conversation (ON DELETE CASCADE, mcp-07b)",
	"provider_advice_sources": "current state: one row per database and provider, its " +
		"last advice fetch (market-09)",
	"chatops_identities": "admin-managed mapping of chat users to accounts, current state",
	"chatops_replay":     "pruned by chatops on every callback (24 h replay window)",
	"config":             "current configuration, not a time-series",
	"config_audit":       "security audit trail of configuration changes",
	"retired_key":        "public key history for historical evidence verification",
	"control_identity":   "one persistent control database identity per installation",
	"crypto_meta":        "key metadata, not a time-series",
	"data_cleanup":       "one row per one-shot cleanup of pg_sage's own data",
	"fact_events": "chained history of fact decisions (audit of who lifted a guard); " +
		"outlives its fact, kept like config_audit",
	"databases": "fleet registry, not a time-series",
	"first_look": "bounded by its writer: firstlook.Store.Save keeps the newest 10 " +
		"reports per database",
	"change_answer": "one answer per change key, replaced in place to preserve operator holds",
	"permission":    "one current permission per registered database, replaced in place",
	"inbox_database_seen": "one bookmark per account and registration, replaced in place " +
		"and removed with its owner or registration (ON DELETE CASCADE)",
	"llm_usage": "control-database ledger pruned at startup by its writer: budget " +
		"counters after 35 days (llmUsageRetention), attributed usage after 400 days " +
		"(llmAttributionRetention, llm-04)",
	"onboarding":            "one row per database, current state",
	"ha_identity":           "HA monitor history, current state, one row per monitor",
	"incident_avoided":      "value ledger; low volume, kept as evidence",
	"io_rate_sample":        "pruned by the IO sampler (verify.io_sample_retention_days)",
	"incidents":             "pruned by rca.PruneResolvedIncidents (resolved_at, findings_days)",
	"migration_run":         "low-volume migration evidence ledger",
	"notification_channels": "configuration",
	"notification_rules":    "configuration",
	"policy":                "standing policy, versioned configuration",
	"query_hints":           "active hints, current state",
	"sre_incident_followup": "one claim per paged incident that keeps its " +
		"diagnosis follow-up at most once (sre-08); low volume, never aged out",
	"recommendation_revision": "immutable revisions; deleted with their terminal " +
		"recommendation (ON DELETE CASCADE, actions_days)",
	"recommendation_transition": "immutable history; deleted with its terminal " +
		"recommendation (ON DELETE CASCADE, actions_days)",
	"rollout_run": "low-volume rollout evidence ledger",
	"runway_samples": "runway series; the runway monitor prunes them on every pass " +
		"(sre.runways.sample_retention_hours)",
	"multixact_member_samples": "multixact member space readings; the runway monitor " +
		"prunes them past 90 days on every pass (guard-02a)",
	"rollout_instance": "per-database steps of a rollout run; low volume",
	"schema_migrations": "migration ledger (config-04b): one row per migration " +
		"step and one catalog fingerprint; purging it would replay every step",
	// Sage SRE M7: earned-autonomy evidence. Purging by age would quietly
	// lower or erase the evidence promotions rest on ("no harmful outcome
	// ever"), so these are kept like the other evidence ledgers.
	"sre_family_autonomy":    "current autonomy level, one row per family x class",
	"sre_autonomy_proposals": "promotion proposals and their human decisions (audit)",
	"sre_autonomy_events":    "append-only autonomy history (audit); updates are refused",
	"sre_autonomy_outcomes":  "append-only live outcomes; promotion evidence",
	"sre_packet_reviews":     "operator shadow reviews; promotion evidence, one per review",
	"sre_game_days": "game-day and local bench runs; low volume (one at a time, " +
		"game days at most one per interval_hours)",
	"bench_fixture_state": "on a bench target, the ALTER SYSTEM settings a fault " +
		"program changed; deleted when reset, at most a few rows",
	"unused_index_clock": "current state: one row per zero-scan index; the analyzer " +
		"deletes a row when its index leaves the clock",
	"trust_ledger_state": "one row per database: when its time-ramp autonomy was " +
		"grandfathered into the trust ledger, and the reconcile cursors",
	"trust_shadow_evidence": "shadow-mode promotion evidence, one row per counted " +
		"shadow decision (like sre_autonomy_outcomes)",
	"mcp_tokens": "admin-managed MCP API credentials; revoked and expired tokens " +
		"are kept as the audit trail of who could act through MCP",
	"config_derived_setting": "derived-settings state, one row per derived " +
		"key (self-configuration)",
	"config_derivation": "derivation ledger; rows only on a change, kept as the " +
		"evidence behind each derived value",
	"review_trigger_state": "current state, one row per database and polling source " +
		"(what the review trigger sources last saw)",
	"review_fleet_member": "the members of a fleet pass, deleted with their pass " +
		"(ON DELETE CASCADE from review_fleet_pass)",
	"schema_baseline":        "current state, one row per object",
	"schema_findings":        "legacy table superseded by findings (v0.11); no writer",
	"sessions":               "expired sessions are deleted by auth's session cleaner",
	"slot_consumer_registry": "current state, one row per slot",
	"sre_change_events": "SRE change feed; aged out by its poller " +
		"(sre.change_events.retention_days)",
	"sre_change_feed_state": "SRE change feed cursors and snapshots, one row per source",
	"sre_service_slos":      "SLO definitions and current error-budget state, one row per SLO",
	"sre_sli_samples": "SLI counter samples; aged out by the SLO engine (the longest " +
		"SLO or burn window plus a day)",
	"sre_slo_transitions": "SLO state history; aged out by the SLO engine " +
		"(sre.timeline_retention_days)",
	"sre_action_proposals": "SRE action proposals; deleted with their investigation " +
		"(ON DELETE CASCADE) by sre retention",
	"sre_maintenance_proposals": "operator maintenance proposals; deleted with their " +
		"investigation (ON DELETE CASCADE) by SRE retention, after the latest " +
		"maintenance change ages out; in-flight and unresolved outcomes are held",
	"sre_budget_reservations": "SRE model budget ledger; deleted with its investigation " +
		"by sre retention (sre.timeline_retention_days) unless the hold is unsettled",
	"sre_database_bindings": "stable SRE database identity, one row per database",
	"sre_deployments":       "the deployment identity, one row",
	"sre_events": "SRE event hash chain; deleted with its investigation by sre " +
		"retention (sre.timeline_retention_days)",
	"sre_evidence": "SRE evidence; aged out by sre retention (sre.evidence_retention_days, " +
		"pinned and live investigations kept, tombstoned)",
	"sre_hypotheses": "SRE hypotheses; deleted with their investigation by sre retention",
	"sre_investigations": "SRE investigations; aged out by sre retention " +
		"(sre.timeline_retention_days, pinned and live kept, tombstoned)",
	"sre_steps": "SRE investigation steps; deleted with their investigation by sre " +
		"retention",
	"sre_tombstones": "what sre retention deleted; one row per investigation and kind",
	"sre_runbooks":   "SRE runbooks, versioned configuration (retired, never deleted)",
	"sre_runbook_versions": "immutable SRE runbook versions and their signatures; the " +
		"audit trail of what was allowed to run",
	"sre_runbook_runs": "SRE runbook run history; deleted with its investigation " +
		"(ON DELETE CASCADE, sre.timeline_retention_days)",
	"sre_investigation_outcomes": "operator verdicts on SRE investigations; deleted with " +
		"their investigation (ON DELETE CASCADE, sre.timeline_retention_days)",
	"table_contract": "declared contracts, current state",
	"toil_model":     "model configuration",
	"users":          "accounts, not a time-series",
}

// mergeExemptions joins exemption maps.
func mergeExemptions(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}
