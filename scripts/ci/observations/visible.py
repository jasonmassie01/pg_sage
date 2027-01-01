"""Retain only displayed metrics, names and advice from the disposable shop."""
import re

PUBLIC = set("""
data items results entries rows page decisions recommendations plans reports advice
feature feature_name incident_family detail decision risk risk_tier verdict repeat_count
category target_object target_table target_schema table_schema table_oid message_text
next_steps explanation finding problem supporting_evidence review_steps rationale
bloat_source bloat_pct bloat_percent estimated_bloat_pct estimated_reclaim_bytes
reclaimable_bytes heap_bytes table_bytes bloat_bytes relation_name size_bytes
estimated_free_bytes reusable_bytes unused_bytes live_tuples dead_tuples table_size_bytes
last_observed_at first_observed_at held_at latest_at taken_at first_at last_at
latest_snapshot_at snapshot_id sampled_at last_success last_success_at last_collected_at
created time ts resource_type object_type resource_id condition class suggested_action
severity_label reason_code
queries queryid query_id query_hash normalized_queryid query_fingerprint fingerprint
interval_mean_ms cumulative_mean_ms interval_calls interval_seconds baseline_ms duration
per_call_ms total_time change_pct change execution_change pct_wall_clock impact
plan plan_change changes regression baseline current_plan past_plan observed_change
estimates estimate actual_rows actual_time root_cause cause root_cause_type suggested_check
latest_ms previous_ms query_preview query_sample queries_at_risk problem_queries
affected_queries slow_queries top_queries recommendation_text evidence_summary tags
active_count event_type affected_count impact_summary counts priority scope
freshness last_seen_utc snapshot_age_seconds last_snapshot_time capture_status outcome group groups checks devices events incidents
alerts findings incidents active recent history issues cases priorities
briefings briefing forecasts totals stats records metadata summary home databases health
growth predictions limits warnings counts series samples last latest snapshot snapshots
capacity sequences signals details open current rows extrapolation evidence metric type
headline title subject text message body name kind category description severity status
reason recommendation recommendations next_step advice action_hint rationale suggested_fix
observed expected target target_name object object_name table table_name schema schema_name
relation sequence sequence_name resource resource_name unit value limit remaining current_value
id finding_id queryid query_id incident_id database database_name count total current_count
rate slope rate_per_day value_per_day predicted_at predicted_days eta eta_days days_remaining
days_to_limit days_left estimated_days deadline exhausts_at exhaustion_at time_to_exhaustion
forecast_at projected_at confidence sample_count increment direction bound warning critical
created_at detected_at first_seen first_seen_at last_seen last_seen_at updated_at observed_at
timestamp collected_at snapshot_at captured_at taken_at snapshot_time latest_snapshot
last_snapshot last_snapshot_at last_collection last_analysis last_analysis_at generated_at
resolved_at started_at closed_at window_start window_end page page_size limit offset
recent_slowdown prior_calls mean_ms until intervals epoch_breaks mean_time_ms
partial truncated total_capped state sentence human_reason as_of
tables relname schemaname n_live_tup n_dead_tup last_analyze last_autoanalyze
last_vacuum last_autovacuum reltuples relpages table_bytes mod_since_analyze
has_more total_count incomplete stale coverage affected_tables affected_objects
open_findings active_incidents blocking_pid wait_seconds family blocked_count chain_depth lock_type wait_type wait_ms
available detected first_detected_at incident_type event count severity blocker_count
affected_sessions blocked_sessions longest_wait_s oldest_wait_seconds root_blocker_pid
blocker_pid blocker blocked lock_chain root cause_name description first_seen_ts
timeline current_state last_detected_at incident_family receipt delivery_status
impact_count impacted_count total_open open_count critical_count warning_count resolved
briefing_id delivered_at content_json stdout needs_you lower_bound held_back held_back_lower_bound
needs_you_lower_bound regressed reverted pending inconclusive label headline_source
period_start period_end without_briefing unavailable
delivery_status delivered created_on headline digest
briefings content digests latest_briefing latest_digest sections gaps window section_items
weekly generated_at suppressed_unchanged delivery delivery_results delivered_at headline
database_count attention_count pending_count affected_databases problem_count
top_cases top_issues urgent need_attention explanation classification opened_at duration_ms elapsed_ms
calls mean_exec_time mean_exec_time_ms total_exec_time avg_duration_ms avg_time_ms
min max max_value min_value last_value percent_used usage_pct used_pct dead_tuple_pct
""".split())
REJECT = re.compile(r"(?i)://|@|apikey|password|credential|authorization|bearer|token|secret|dsn=")


def related(text, markers):
    return any(word.lower() in text.lower() for word in markers)


def projection(x, depth=0):
    if depth > 9:
        return None
    if isinstance(x, list):
        return [projection(v, depth + 1) for v in x[:200]]
    if isinstance(x, dict):
        result = {}
        for key, value in x.items():
            if key.lower() not in PUBLIC or isinstance(value, str) and REJECT.search(value):
                continue
            result[key] = projection(value, depth + 1)
        return result
    if isinstance(x, str):
        return None if REJECT.search(x) else x[:2000]
    return x if isinstance(x, (int, float, bool)) else None


def sample(status, body):
    if status != 200 or not isinstance(body, (list, dict)):
        return None
    return projection(body)
