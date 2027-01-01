-- Run with psql -X on an explicitly selected, disposable provider database.
-- This is a read-only inventory. No grants, extension changes or table operations.
\set ON_ERROR_STOP on
BEGIN READ ONLY;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL lock_timeout = '500ms';
SET LOCAL statement_timeout = '3s';
SET LOCAL idle_in_transaction_session_timeout = '15s';

DO $check$
BEGIN
    IF current_setting('server_version_num')::int / 10000 <> 19 OR
       current_setting('server_version') !~ '^19[.][0-9]+($|[ .-])' THEN
        RAISE EXCEPTION 'This rehearsal requires PostgreSQL 19 on a released build';
    END IF;
END
$check$;

-- Inspect setting names only. An unset, hidden or unloaded module is inconclusive.
-- pg_plan_advice is a loadable library and need not have a pg_extension entry.
SELECT json_build_object(
    'version_num', current_setting('server_version_num')::integer,
    'read_only_probe', current_setting('transaction_read_only')::boolean,
    'standby', pg_is_in_recovery(),
    'default_read_only', current_setting('default_transaction_read_only')::boolean,
    'effective_wal_level', current_setting('effective_wal_level', true),
    'repack_slots', current_setting('max_repack_replication_slots', true)::integer,
    'progress_view', to_regclass('pg_catalog.pg_stat_progress_repack') IS NOT NULL,
    'plan_advice_setting', EXISTS (
        SELECT FROM pg_settings WHERE name = 'pg_plan_advice.advice'),
    'stash_advice_setting', EXISTS (
        SELECT FROM pg_settings WHERE name = 'pg_stash_advice.stash_name'),
    'stash_available', EXISTS (
        SELECT FROM pg_available_extensions WHERE name = 'pg_stash_advice'),
    'stash_installed', EXISTS (
        SELECT FROM pg_extension WHERE extname = 'pg_stash_advice')
) AS postgres_19_inventory;
ROLLBACK;
