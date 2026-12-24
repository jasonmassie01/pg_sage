package schema

// A recovery or specialist effect can be authorized by an existing action
// or policy decision without an open finding. References survive retention.
// Older attempts remain fenced by their original idempotency key.
const ddlEffectAttempts = `
DO $effect_attempt$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_catalog.pg_attribute
               WHERE attrelid='sage.execution_attempt'::regclass
                 AND attname='finding_id' AND attnotnull AND NOT attisdropped) THEN
        ALTER TABLE sage.execution_attempt ALTER COLUMN finding_id DROP NOT NULL;
    END IF;
END
$effect_attempt$;
ALTER TABLE sage.execution_attempt
    ADD COLUMN IF NOT EXISTS effect_kind text NOT NULL DEFAULT 'finding',
    ADD COLUMN IF NOT EXISTS source_action_id bigint,
    ADD COLUMN IF NOT EXISTS target_key text;
CREATE UNIQUE INDEX IF NOT EXISTS execution_attempt_open_target
    ON sage.execution_attempt (database_name, target_key)
    WHERE target_key IS NOT NULL AND state IN ('indeterminate','executed_but_unrecorded');
CREATE INDEX IF NOT EXISTS execution_attempt_source
    ON sage.execution_attempt (source_action_id) WHERE source_action_id IS NOT NULL;
`
