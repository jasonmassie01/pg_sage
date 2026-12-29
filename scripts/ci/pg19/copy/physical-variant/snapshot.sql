BEGIN ISOLATION LEVEL REPEATABLE READ, READ ONLY;
SELECT to_regprocedure('public.astra_down_value()') IS NOT NULL AS has_down,
       to_regprocedure('public.astra_patch_value()') IS NOT NULL AS has_patch,
       to_regprocedure('public.astra_nodefault_value()') IS NOT NULL AS has_nodefault
\gset
\set down -
\set patch -
\set nodefault -
\if :has_down
    SELECT coalesce(public.astra_down_value()::text, 'NULL') AS down \gset
\endif
\if :has_patch
    SELECT coalesce(public.astra_patch_value()::text, 'NULL') AS patch \gset
\endif
\if :has_nodefault
    SELECT coalesce(public.astra_nodefault_value()::text, 'NULL') AS nodefault \gset
\endif

WITH versions AS (
    SELECT extname, extversion,
           CASE extname WHEN 'astra_down' THEN 1 WHEN 'astra_patch' THEN 2 ELSE 3 END AS pos
    FROM pg_catalog.pg_extension WHERE extname <> 'plpgsql'
)
SELECT count(*),
       encode(sha256(convert_to(string_agg(id::text || ':' || v, '|' ORDER BY id),
                                'UTF8')), 'hex'),
       coalesce((SELECT string_agg(extname::text || '=' || extversion, ',' ORDER BY pos, extname)
                 FROM versions), '-'),
       :'down', :'patch', :'nodefault'
FROM public.sample;
COMMIT;
