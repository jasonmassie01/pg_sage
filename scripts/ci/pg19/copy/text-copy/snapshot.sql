SELECT :'major'::int >= 15 AS has_versions
\gset
\if :has_versions
    SELECT coalesce(pg_database_collation_actual_version(oid), '-') AS running
    FROM pg_catalog.pg_database WHERE datname = current_database()
    \gset
\else
    \set running -
\endif

-- The materialized input has no predicate or reference to a stored index expression
-- in a qualification. Compute truth directly over all original words.
WITH words AS MATERIALIZED (
    SELECT k, w, to_tsvector('pg_catalog.simple',w) AS fresh, app, doc
    FROM public.catalog
), digests AS (
    SELECT count(*),
        encode(sha256(convert_to(
            string_agg(k::text || ':' || w, ',' ORDER BY k), 'UTF8')), 'hex') AS raw_sha,
        encode(sha256(convert_to(
            string_agg(k::text || ':' || fresh::text, ',' ORDER BY k), 'UTF8')), 'hex') AS vector,
        encode(sha256(convert_to(
            string_agg(k::text || ':' || app::text, ',' ORDER BY k), 'UTF8')), 'hex') AS app_sha,
        encode(sha256(convert_to(
            string_agg(k::text || ':' || doc::text, ',' ORDER BY k), 'UTF8')), 'hex') AS doc_sha,
        coalesce(string_agg(k::text, ',' ORDER BY k) FILTER (WHERE app IS DISTINCT FROM fresh),
                 '-') AS stale_app,
        coalesce(string_agg(k::text, ',' ORDER BY k) FILTER (WHERE doc IS DISTINCT FROM fresh),
                 '-') AS stale_doc,
        coalesce(string_agg(k::text, ',' ORDER BY k) FILTER (
            WHERE fresh @@ plainto_tsquery('pg_catalog.simple','foo')), '-') AS truth
    FROM words
)
SELECT ctl.system_identifier::text, current_setting('server_version_num'),
       coalesce(to_jsonb(d)->>'datlocprovider','c'), pg_encoding_to_char(d.encoding),
       d.datcollate, d.datctype,
       coalesce(to_jsonb(d)->>'datlocale',to_jsonb(d)->>'daticulocale','-'),
       coalesce(to_jsonb(d)->>'datcollversion','-'), :'running', digests.*
FROM pg_catalog.pg_database d CROSS JOIN pg_catalog.pg_control_system() ctl CROSS JOIN digests
WHERE d.datname = current_database();
