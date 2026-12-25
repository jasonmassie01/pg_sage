package schema

// The partial unique index fences work across sidecars. A worker is registered
// only for user approvals and scheduled actions. Plan rows have a separate owner.
// Never infer success from a prior version's expired, incomplete decision.
const ddlChangeWorker = `
SET LOCAL lock_timeout = '2s';
ALTER TABLE sage.action_queue
 ADD COLUMN IF NOT EXISTS holds_change_slot boolean NOT NULL DEFAULT true,
 ADD COLUMN IF NOT EXISTS worker text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS started_at timestamptz,
 ADD COLUMN IF NOT EXISTS heartbeat_at timestamptz,
 ADD COLUMN IF NOT EXISTS failure_code text NOT NULL DEFAULT '',
 ADD COLUMN IF NOT EXISTS failure_detail text NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS action_queue_one_running
 ON sage.action_queue ((1))
 WHERE status='approved' AND worker <> '' AND holds_change_slot;
UPDATE sage.action_queue SET status='failed',verification_status='failed',
 last_attempt_at=now(), failure_code='restarted',
 reason='Approval expired before the outcome was recorded. Inspect the target before retrying.',
 failure_detail='Inspect the previous attempt and review a fresh proposal.'
 WHERE status='approved' AND worker='' AND expires_at<now()
   AND decided_at<now()-interval '24 hours' AND action_log_id IS NULL
   AND COALESCE(identity_key,'') NOT LIKE 'plan_step:%'
   AND NOT EXISTS (SELECT 1 FROM sage.execution_attempt a
       WHERE a.finding_id=action_queue.finding_id AND
         a.pre_state->'proposal'->>'queue_id'=action_queue.id::text);
`
