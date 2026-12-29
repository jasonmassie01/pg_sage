BEGIN;
\if :pin
SET LOCAL default_toast_compression = 'pglz';
\endif

-- Reuse the source datum as-is, even when the destination has a different declaration.
INSERT INTO public.probes
SELECT 'raw', id, body, body, body, tiny
FROM public.originals;

-- Construct identical text independently of any stored datum.
WITH inputs AS (
    SELECT i, repeat('receipt-' || lpad(i::text, 2, '0') || '/', 1024) AS body,
           '.' || lpad(i::text, 2, '0') AS tiny
    FROM generate_series(1, 20) AS s(i)
)
INSERT INTO public.probes
SELECT 'regen', i, body, body, body, tiny FROM inputs;

\ir snapshot.sql
ROLLBACK;
SELECT 'rollback', setting, reset_val, source, (SELECT count(*) FROM public.originals),
       (SELECT count(*) FROM public.probes)
FROM pg_catalog.pg_settings WHERE name = 'default_toast_compression';
