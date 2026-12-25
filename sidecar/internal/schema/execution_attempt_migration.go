package schema

// A pre-effect intent survives both an unavailable action ledger and a process
// crash. IDs are immutable receipts: retention of actions or findings must not
// cascade into loss of an unresolved attempt.
const ddlExecutionAttempts = `
ALTER TABLE sage.action_queue ADD COLUMN IF NOT EXISTS precondition_hash text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS sage.execution_attempt (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    database_name text NOT NULL,
    finding_id bigint NOT NULL,
    recommendation_id bigint,
    revision integer,
    content_hash text NOT NULL,
    decision_id bigint,
    claim_number integer,
    idempotency_key text NOT NULL,
    operation text NOT NULL,
    inverse text NOT NULL,
    pre_state jsonb NOT NULL,
    state text NOT NULL DEFAULT 'indeterminate'
        CHECK (state IN ('indeterminate', 'executed_but_unrecorded', 'recorded', 'failed')),
    action_id bigint,
    started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    settled_at timestamptz,
    CHECK ((state IN ('failed','recorded')) = (action_id IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS execution_attempt_open_key
ON sage.execution_attempt (database_name, idempotency_key)
WHERE state IN ('indeterminate','executed_but_unrecorded');
CREATE INDEX IF NOT EXISTS execution_attempt_open_claim
ON sage.execution_attempt (recommendation_id)
WHERE state IN ('indeterminate','executed_but_unrecorded');
`
