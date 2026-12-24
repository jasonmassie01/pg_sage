package verify

import (
	"context"
	"errors"
	"fmt"
)

// maxOpenTargetIDs bounds one read of the open targets; the collector
// pins at most 64 of them a cycle (collection-07).
const maxOpenTargetIDs = 256

// The manual executor writes a verification row only when it finishes.
// Keep the exact approved query observable through the separate plan
// watch, even if a successful index takes it out of the top-N. A running
// step can be recovering between ledger commit and engine settlement.
// After execution the watch deadline governs, not proposal admission TTL.
const reviewTargetsSQL = `
 SELECT s.target_queryids[1] AS queryid, l.executed_at AS active_since
 FROM sage.plan p
 JOIN sage.review_proposal r ON r.plan_id=p.id AND r.plan_hash=p.plan_hash
 JOIN sage.plan_step s ON s.plan_id=p.id AND s.ordinal=1 AND s.finding_id=r.finding_id
 JOIN sage.plan_approval a ON a.plan_id=p.id AND a.plan_hash=p.plan_hash AND a.voided_at IS NULL
 LEFT JOIN sage.plan_step_approval d ON d.step_id=s.id AND d.voided_at IS NULL
 JOIN sage.action_queue q ON q.id=s.queue_id AND q.finding_id=s.finding_id
 JOIN sage.action_log l ON l.id=q.action_log_id AND l.finding_id=s.finding_id
 JOIN sage.action_outcome o ON o.action_log_id=l.id
 WHERE p.status='running' AND p.pause_reason='' AND r.physical_database=current_database()
   AND r.database_oid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
   AND (d.plan_hash=p.plan_hash OR (d.id IS NULL AND a.mode<>'step'))
   AND q.decided_by=coalesce(d.approver_user_id,a.approver_user_id) AND q.decided_by=l.approved_by
   AND q.status='executed' AND q.precondition_hash=r.revision AND q.proposed_by=p.origin_ref
   AND q.identity_key='plan_step:'||p.id||':'||s.id
   AND ((s.state='running' AND s.action_log_id IS NULL) OR
        (s.state IN ('executed','judging') AND s.action_log_id=l.id AND s.executed_at IS NOT NULL))
   AND least(s.executed_at,l.executed_at)+make_interval(mins=>s.deadline_minutes)>now()
   AND l.outcome IN ('monitoring','pending','interrupted','success')
   AND o.verdict IN ('pending','improved','neutral') AND o.action_class='index_create'
   AND cardinality(s.target_queryids)=1 AND s.target_queryids[1]<>0
   AND l.before_state->'review_target_queryid'=to_jsonb(s.target_queryids[1])
   AND o.predicted->'target_queryids'=to_jsonb(s.target_queryids)`

// openTargetIDsSQL lists the target queryids of the verifications still
// open, oldest verification first, each once. A criterion whose TargetIDs
// is not an array, and elements that are not int8 integers (a number past
// the int8 range included), are skipped rather than failing the read: one
// bad row must not drop every other watch's pins. The CASE keeps the
// numeric cast behind the pattern, whatever order the quals run in.
const openTargetIDsSQL = `SELECT t.queryid FROM (
	SELECT e.value::int8 AS queryid, v.created_at AS active_since
	  FROM sage.verification v
	 CROSS JOIN LATERAL jsonb_array_elements_text(
	       CASE WHEN jsonb_typeof(v.criterion->'TargetIDs') = 'array'
	            THEN v.criterion->'TargetIDs' ELSE '[]'::jsonb END) AS e(value)
	 WHERE v.completed_at IS NULL
	   AND CASE WHEN e.value ~ '^-?[0-9]{1,19}$'
	            THEN e.value::numeric BETWEEN -9223372036854775808 AND 9223372036854775807
	            ELSE false END
	 UNION ALL` + reviewTargetsSQL + `
 ) t
 GROUP BY t.queryid
 ORDER BY min(t.active_since), t.queryid
 LIMIT $1`

// OpenTargetIDs is the target queryids of the open verifications, oldest
// first: the collector samples them whatever their rank, so a target that
// leaves the top-N after its index still has its evidence
// (collection-07). Both verification and plan pins survive a restart.
func (s *PostgresStateStore) OpenTargetIDs(ctx context.Context) ([]int64, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("verify state pool is unavailable")
	}
	rows, err := s.pool.Query(ctx, openTargetIDsSQL, maxOpenTargetIDs)
	if err != nil {
		return nil, fmt.Errorf("read open verification targets: %w", err)
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan open verification target: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read open verification targets: %w", err)
	}
	return ids, nil
}
