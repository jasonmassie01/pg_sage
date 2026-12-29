-- Compare stored attributes with expressions made from identical bytes.
BEGIN;
CREATE TEMP TABLE astra_storage (
    id integer NOT NULL,
    ordinary text NOT NULL,
    outside_value text NOT NULL,
    tiny text NOT NULL,
    missing text
) ON COMMIT DROP;
ALTER TABLE astra_storage ALTER COLUMN outside_value SET STORAGE EXTERNAL;
INSERT INTO astra_storage (id, ordinary, outside_value, tiny)
SELECT i, repeat(token, 1024), repeat(token, 1024), '.' || lpad(i::text, 2, '0')
FROM generate_series(1, 20) s(i)
CROSS JOIN LATERAL (SELECT 'receipt-' || lpad(i::text, 2, '0') || '/') AS data(token);

SELECT 'policy', ctl.system_identifier, current_database(),
       current_setting('default_toast_compression'),
       (SELECT string_agg(attname::text || '=' || attstorage::text, ',' ORDER BY attnum)
        FROM pg_attribute WHERE attrelid = 'pg_temp.astra_storage'::regclass AND attnum > 0)
FROM pg_control_system() ctl;

SELECT 'sample', id, coalesce(pg_column_compression(ordinary), 'none'),
       coalesce(pg_column_compression(outside_value), 'none'),
       coalesce(pg_column_compression(ordinary || ''), 'none'),
       coalesce(pg_column_compression(tiny), 'none'),
       coalesce(pg_column_compression(missing), 'none'),
       missing IS NULL, pg_column_size(ordinary), pg_column_size(outside_value),
       repeat('receipt-' || lpad(id::text, 2, '0') || '/', 1024) = ordinary
FROM pg_temp.astra_storage ORDER BY id;

SELECT 'client', id, ordinary, outside_value, tiny FROM pg_temp.astra_storage ORDER BY id;
ROLLBACK;
SELECT 'rollback', to_regclass('pg_temp.astra_storage') IS NULL,
       (SELECT count(*) FROM public.originals), (SELECT count(*) FROM public.probes);
