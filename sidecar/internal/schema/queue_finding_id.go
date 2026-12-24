package schema

// Existing queue entries can reference any findings.id. Avoid taking a table
// lock once the column is wide, including on a retry after a ledger failure.
const ddlQueueFindingID = `
SET LOCAL lock_timeout = '2s';
DO $$
DECLARE
    kind regtype;
BEGIN
    SELECT atttypid INTO kind
    FROM pg_catalog.pg_attribute
    WHERE attrelid = 'sage.action_queue'::regclass AND attname = 'finding_id'
        AND NOT attisdropped;
    IF kind = 'pg_catalog.int4'::regtype THEN
        ALTER TABLE sage.action_queue ALTER COLUMN finding_id TYPE bigint;
    ELSIF kind IS DISTINCT FROM 'pg_catalog.int8'::regtype THEN
        RAISE EXCEPTION 'Expected integer or bigint for sage.action_queue.finding_id, found %',
            coalesce(kind::text, 'no column') USING ERRCODE = '42804';
    END IF;
END $$;
`
