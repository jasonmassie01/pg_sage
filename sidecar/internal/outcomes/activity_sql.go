package outcomes

// Take the watermark before opening the data snapshot. now() is the transaction
// start in PostgreSQL. An older uncommitted writer can become visible after
// this read with a timestamp well before it. Uninspectable writers (including
// prepared transactions) and standbys cannot certify a complete source.
const activityClockSQL = `/* pg_sage */ SELECT statement_timestamp(),
 least(min(a.xact_start), (
   SELECT min(client.xact_start) FROM pg_catalog.pg_stat_activity client
   WHERE client.datname=current_database() AND client.pid<>pg_backend_pid()
     AND client.usename=session_user
     AND client.application_name=current_setting('application_name')
     AND client.backend_type='client backend')),
 pg_is_in_recovery() OR count(*) FILTER (WHERE a.xact_start IS NULL) > 0
 FROM pg_catalog.pg_locks l
 LEFT JOIN pg_catalog.pg_stat_activity a ON a.pid=l.pid
 WHERE l.database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
   AND l.pid IS DISTINCT FROM pg_backend_pid()
   AND l.mode IN ('RowExclusiveLock','ShareRowExclusiveLock','AccessExclusiveLock')
   AND l.relation IN ('sage.action_log'::regclass,'sage.action_outcome'::regclass,
                      'sage.plan_step'::regclass,'sage.plan_event'::regclass,
                      'sage.execution_attempt'::regclass)`

// Use the action and its exact step, never the plan's general updated_at.
// A step_reverted event can also be the *start* of a reversal. Only the
// current state, matching step, contract and destination explain the event.
// Unexpected duplicate links fail coverage and retain the adverse evidence.
// The two ordered streams fit the change indexes. Keep old steps, interrupted
// work, recoveries and undated or adverse decisions before paging. Only fetch
// the full rows for selected IDs, including the missing-history sentinel.
const activityFacts = `/* pg_sage */ WITH steps AS (
 SELECT DISTINCT ON (s.action_log_id) s.action_log_id, s.id, s.state, s.verdict,
   s.verdict_at, s.plan_id, p.plan_hash, count(*) OVER (PARTITION BY s.action_log_id)>1 AS ambiguous
 FROM sage.plan_step s JOIN sage.plan p ON p.id=s.plan_id
 WHERE s.action_log_id IS NOT NULL
 ORDER BY s.action_log_id, (s.verdict IS NOT DISTINCT FROM 'regressed') DESC, s.id DESC
), interrupted AS (
 SELECT source_action_id, max(started_at) AS started
 FROM sage.execution_attempt
 WHERE source_action_id IS NOT NULL AND state IN ('indeterminate','executed_but_unrecorded')
 GROUP BY source_action_id
), actions AS (
 SELECT id, executed_at, outcome, measured_at
 FROM sage.action_log WHERE outcome <> 'failed' ORDER BY executed_at, id
), decisions AS (
 SELECT action_log_id, verdict, decided_at
 FROM sage.action_outcome WHERE verdict <> 'pending' ORDER BY action_log_id
), facts AS (
 SELECT a.id, a.executed_at, s.id AS step_id, a.outcome,
   COALESCE(o.verdict='regressed' OR s.verdict='regressed',false)
     OR a.outcome='regressed' AS regressed,
   greatest(CASE WHEN o.verdict<>'pending' THEN o.decided_at END,
     CASE WHEN s.verdict IS NOT NULL THEN s.verdict_at END,
     CASE WHEN a.outcome IN ('verification_expired','regressed','unverifiable')
       THEN a.measured_at END) AS decided_at,
   s.ambiguous OR (o.verdict<>'pending' AND o.decided_at IS NULL)
     OR (s.verdict IS NOT NULL AND s.verdict_at IS NULL) AS undated,
   CASE WHEN a.outcome IN ('rolled_back','reverted','already_restored') THEN 'rolled_back'
     WHEN x.started IS NOT NULL THEN 'interrupted'
     WHEN a.outcome IN ('rollback_failed','rolling_back','rollback_skipped','rollback_withheld')
       THEN a.outcome
     WHEN s.state='reverted' THEN 'rolled_back'
     WHEN s.state='reverting' THEN 'rolling_back'
     WHEN s.state='failed' AND s.verdict IS NOT NULL THEN 'rollback_failed'
     END AS recovery,
   CASE WHEN a.outcome IN ('rolled_back','reverted','already_restored') THEN a.measured_at
     WHEN x.started IS NOT NULL THEN x.started
     WHEN a.outcome IN ('rollback_failed','rolling_back','rollback_skipped','rollback_withheld')
       THEN a.measured_at
     WHEN s.state IN ('reverting','reverted','failed') THEN (
       SELECT e.created_at FROM sage.plan_event e
       WHERE e.plan_id=s.plan_id AND e.step_id=s.id AND e.plan_hash=s.plan_hash
         AND (e.kind='step_reverted' OR
              (s.state<>'reverted' AND e.kind IN ('step_executed','verdict')))
         AND e.detail->>'to'=s.state
       ORDER BY e.id DESC LIMIT 1)
     END AS recovery_at
 FROM actions a
 LEFT JOIN decisions o ON o.action_log_id=a.id
 LEFT JOIN steps s ON s.action_log_id=a.id
 LEFT JOIN interrupted x ON x.source_action_id=a.id
 WHERE a.executed_at >= $1 OR o.decided_at >= $1 OR o.verdict='regressed'
    OR (o.verdict IS NOT NULL AND o.decided_at IS NULL)
    OR s.id IS NOT NULL OR x.started IS NOT NULL
    OR a.outcome IN ('regressed','verification_expired','unverifiable','rolled_back',
      'reverted','already_restored','rollback_failed','rolling_back','rollback_skipped',
      'rollback_withheld')
)`

// Bound recent activity and outstanding harm independently, before loading
// descriptions or predictions. Keep one extra sentinel for missing history,
// even if the undated decision would itself be outside both returned pages.
const activityPageSQL = `, timeline AS (
 SELECT *, greatest(executed_at, decided_at, recovery_at) AS activity_at,
   CASE WHEN recovery IS NULL THEN regressed
     WHEN recovery='rolled_back' THEN recovery_at IS NULL AND
       outcome NOT IN ('rolled_back','reverted','already_restored')
     ELSE true END AS outstanding,
   COALESCE(undated,false) OR
     (recovery IS NOT NULL AND recovery_at IS NULL)
     OR (outcome IN ('verification_expired','regressed','unverifiable') AND decided_at IS NULL)
     OR greatest(executed_at, decided_at, recovery_at)>statement_timestamp()+interval '5 seconds'
     AS missed
 FROM facts
), recent AS (
 SELECT id FROM timeline WHERE activity_at>$1 OR ($2 AND activity_at=$1)
 ORDER BY activity_at DESC,id DESC LIMIT $3
), harm AS (
 SELECT id FROM timeline WHERE outstanding
 ORDER BY activity_at DESC,id DESC LIMIT $3
), missing AS (
 SELECT id FROM timeline WHERE missed LIMIT 1
), picked AS (
 SELECT id FROM recent UNION SELECT id FROM harm UNION SELECT id FROM missing
)`

// Omit free-form justification and verdict notes. The Inbox needs timing,
// counts and the measured difference, never raw evidence or operator text.
// Match the value ledger's net credit while retaining every recovery row.
const activitySQL = activityFacts + activityPageSQL + `
 SELECT al.id, al.executed_at, left(al.action_type,100), al.outcome,
   CASE WHEN al.rollback_sql ~ '[^[:space:]]' AND f.category IS DISTINCT FROM 'sre_maintenance'
     THEN 'stored' ELSE '' END,
   CASE WHEN al.outcome='success' THEN al.toil_minutes_saved::float8 END,
   ''::text,
   (al.approved_by IS NOT NULL OR q.decided_by IS NOT NULL), al.principal_id IS NOT NULL,
   CASE WHEN octet_length(d.evidence_id)<=200 THEN d.evidence_id ELSE '' END, al.finding_id,
   COALESCE(o.verdict,''), o.predicted, o.observed, ''::text,
   st.plan_id, COALESCE(st.verdict,''), st.expected_pct::float8,
   COALESCE(st.expected_direction,''), COALESCE(st.metric,''),
   COALESCE(st.expected_source,''), COALESCE(p.pack_hash,''), NULL::jsonb,
   t.activity_at, t.decided_at, t.recovery_at, COALESCE(t.recovery,''),
   CASE WHEN t.decided_at=al.measured_at AND al.outcome='verification_expired' THEN 'expired'
     WHEN t.decided_at=al.measured_at AND al.outcome='unverifiable' THEN 'unverifiable'
     WHEN t.decided_at=st.verdict_at THEN COALESCE(st.verdict,'')
     ELSE '' END,
   t.regressed, t.outstanding, t.missed, recent.id IS NOT NULL, harm.id IS NOT NULL,
   o.decided_at, o.window_start, o.window_end,
   jsonb_build_object('mean_ms', o.evidence #> '{comparison,before,mean_ms}',
                      'calls', o.evidence #> '{comparison,before,calls}'),
   jsonb_build_object('mean_ms', o.evidence #> '{comparison,after,mean_ms}',
                      'calls', o.evidence #> '{comparison,after,calls}'),
   COALESCE(v.verdict, CASE WHEN al.verification_id IS NULL THEN '' ELSE 'unconfirmed' END),
   v.next_evaluation_at, v.hard_deadline_at
 FROM picked JOIN timeline t ON t.id=picked.id
 JOIN LATERAL (SELECT * FROM sage.action_log WHERE id=t.id LIMIT 1) al ON true
 LEFT JOIN recent ON recent.id=t.id LEFT JOIN harm ON harm.id=t.id
 LEFT JOIN sage.plan_step st ON st.id=t.step_id
 LEFT JOIN sage.plan p ON p.id=st.plan_id
 LEFT JOIN sage.verification v ON v.id=al.verification_id AND v.action_log_id=al.id
   AND v.completed_at IS NULL AND v.verdict IN ('pending','extended')
 LEFT JOIN LATERAL (
   SELECT * FROM sage.action_outcome WHERE action_log_id=al.id LIMIT 1) o ON true
 LEFT JOIN LATERAL (
   SELECT category FROM sage.findings WHERE id=al.finding_id LIMIT 1) f ON true` + ledgerDetails + `
 ORDER BY t.activity_at DESC, t.id DESC`
