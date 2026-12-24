# Upgrading the action queue

A finding ID can exceed 2,147,483,647. This release widens the link in
`sage.action_queue` from integer to bigint so a valid finding can still enter
the queue. The queue's own ID, status and approval records keep their meaning.

## Before rolling out

The first upgrade of each affected database needs an ACCESS EXCLUSIVE lock
and a one-time rewrite of the queue and its indexes. Check table size, free
disk, backups and long running transactions before starting. Run this on
each monitored database that already has the queue.

```sql
SELECT format_type(atttypid, atttypmod) AS finding_id_type,
       pg_size_pretty(pg_total_relation_size(attrelid)) AS queue_size
FROM pg_catalog.pg_attribute
WHERE attrelid = 'sage.action_queue'::regclass
  AND attname = 'finding_id' AND NOT attisdropped;
```

A bigint result needs no rewrite. For an ordinary integer column the sidecar
runs the upgrade in a transaction with a two-second lock wait, retrying lock
conflicts within the ten-second step budget. A timeout rolls back the step.
Clear the contention and restart the sidecar to retry. If the column is
missing or has a custom type, investigate the schema before starting.

## Large queues

If the rewrite might exceed ten seconds, schedule the change with the
database owner before upgrading. Pause the sidecar and other queue writers.
Confirm the column is still integer. Use a transaction with a short lock
wait and a statement timeout appropriate to the maintenance window.

```sql
BEGIN;
SET LOCAL lock_timeout = '2s';
ALTER TABLE sage.action_queue ALTER COLUMN finding_id TYPE bigint;
COMMIT;
```

Recheck the column and pending count before resuming service. An interrupted
upgrade can be retried. Startup checks the type before attempting the rewrite
and manages the migration ledger itself.
