package schema

// Keep one source of truth for the claim, queue entry, receipt and retry history.
// An upgrade phase has up to 10,000 items, then up to 49 separately reviewed builds.
// Validation still limits all ordinary plans to fifty steps.
const ddlPlanStepItem = `
SET LOCAL lock_timeout = '5s';
ALTER TABLE sage.plan_step DROP CONSTRAINT IF EXISTS plan_step_ordinal_check;
ALTER TABLE sage.plan_step ADD CONSTRAINT plan_step_ordinal_check CHECK (
    ordinal BETWEEN 1 AND 50 OR
    (ordinal BETWEEN 51 AND 10049 AND kind='action' AND finding_id IS NOT NULL AND
     action_type IN ('analyze_table','reindex_concurrently')));
CREATE OR REPLACE VIEW sage.plan_step_item AS
SELECT s.plan_id, s.id AS step_id, s.ordinal,
       regexp_replace(s.proposed_sql, '^ANALYZE (ONLY )?', '') AS object,
       (p.scope->'upgrade_targets'->(s.ordinal-1)->>'relation_oid')::oid AS object_oid,
       s.proposed_sql AS sql,
       CASE WHEN s.state='kept' THEN 'done'
            WHEN s.state IN ('pending','skipped','failed') THEN s.state
            WHEN s.state IN ('halted','reverted') THEN 'unknown'
            ELSE 'running' END AS state,
       s.state_reason AS reason, s.action_log_id, s.verdict_at AS finished_at,
       s.queue_id, s.attempt
FROM sage.plan_step s JOIN sage.plan p ON p.id=s.plan_id
WHERE p.origin='generator' AND p.created_by='pg_sage post_upgrade'
  AND p.scope ? 'upgrade_targets' AND s.action_type='analyze_table';
`
