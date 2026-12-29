-- Storage measurements are taken on the actual table attributes before client decoding.
SELECT 'config', current_setting('server_version_num'), c.system_identifier, current_database(),
       s.setting, s.boot_val, s.reset_val, s.source
FROM pg_catalog.pg_control_system() c CROSS JOIN pg_catalog.pg_settings s
WHERE s.name = 'default_toast_compression';

SELECT 'declaration', string_agg(a.attname::text || '=' ||
       coalesce(nullif(a.attcompression::text, ''), 'auto'), ',' ORDER BY a.attnum)
FROM pg_catalog.pg_attribute a
WHERE a.attrelid = 'public.probes'::regclass AND NOT a.attisdropped
  AND a.attname IN ('ordinary', 'declared_p', 'declared_l', 'tiny');

SELECT 'old', id, coalesce(pg_column_compression(body), 'none'), pg_column_size(body),
       coalesce(pg_column_compression(tiny), 'none'), pg_column_size(tiny)
FROM public.originals ORDER BY id;

SELECT route, id,
       coalesce(pg_column_compression(ordinary), 'none'), pg_column_size(ordinary),
       coalesce(pg_column_compression(declared_p), 'none'), pg_column_size(declared_p),
       coalesce(pg_column_compression(declared_l), 'none'), pg_column_size(declared_l),
       coalesce(pg_column_compression(tiny), 'none'), pg_column_size(tiny)
FROM public.probes ORDER BY route, id;

-- Return every byte to the client on a separate query. Never print payloads to the job log.
SELECT 'base', id, body, tiny FROM public.originals ORDER BY id;
SELECT 'read', route, id, ordinary, declared_p, declared_l, tiny
FROM public.probes ORDER BY route, id;
