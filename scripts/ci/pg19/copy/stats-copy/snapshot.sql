-- Read catalog rows even when a public view does not expose a particular field.
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT :'major' = '14' AS legacy \gset
\if :legacy
    \set inherited 'NULL::boolean'
\else
    \set inherited 'd.stxdinherit'
\endif

WITH visible AS (
    SELECT attrelid, count(*) AS n
    FROM pg_catalog.pg_attribute
    WHERE attrelid IN ('pg_catalog.pg_stats'::regclass, 'pg_catalog.pg_stats_ext_exprs'::regclass)
      AND attname IN ('range_length_histogram', 'range_empty_frac', 'range_bounds_histogram')
      AND NOT attisdropped
    GROUP BY attrelid
)
SELECT 'meta', current_setting('server_version_num'), ctl.system_identifier, current_database(),
       current_setting('autovacuum'), current_setting('track_counts'),
       coalesce((SELECT n FROM visible WHERE attrelid = 'pg_catalog.pg_stats'::regclass), 0),
       coalesce((SELECT n FROM visible
                 WHERE attrelid = 'pg_catalog.pg_stats_ext_exprs'::regclass), 0)
FROM pg_catalog.pg_control_system() ctl;

SELECT 'table', c.relname, c.relkind, c.relpages, c.reltuples, c.relallvisible,
       to_jsonb(c)->>'relallfrozen', t.last_analyze, t.last_autoanalyze,
       t.analyze_count, t.autoanalyze_count
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_stat_all_tables t ON t.relid = c.oid
WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
ORDER BY c.relname;

-- On 14 the inheritance flag is derived from the relation. An absent row has no flag.
SELECT 'object', c.relname, x.stxname, coalesce(:inherited, c.relkind = 'p'),
       CASE WHEN d.stxoid IS NULL THEN 'absent'
            WHEN :inherited IS NULL THEN 'derived' ELSE 'measured' END,
       d.stxoid IS NOT NULL, x.stxkind::text, x.stxkeys::text, d.stxdndistinct::text,
       d.stxddependencies::text, d.stxdmcv IS NOT NULL, cardinality(d.stxdexpr),
       pg_get_expr(x.stxexprs, x.stxrelid)
FROM pg_catalog.pg_statistic_ext x
JOIN pg_catalog.pg_class c ON x.stxrelid = c.oid
LEFT JOIN pg_catalog.pg_statistic_ext_data d ON d.stxoid = x.oid
WHERE c.relnamespace = 'public'::regnamespace
ORDER BY c.relname, x.stxname, 4;

SELECT 'pair', c.relname, x.stxname, coalesce(:inherited, c.relkind = 'p'),
       m.values::text, m.nulls::text, m.frequency, m.base_frequency
FROM pg_catalog.pg_statistic_ext x
JOIN pg_catalog.pg_class c ON x.stxrelid = c.oid
JOIN pg_catalog.pg_statistic_ext_data d ON d.stxoid = x.oid
CROSS JOIN LATERAL pg_catalog.pg_mcv_list_items(d.stxdmcv) AS m
WHERE c.relnamespace = 'public'::regnamespace
ORDER BY c.relname, x.stxname, 4, 5;

-- Key on the statistic kind rather than its physical slot number.
WITH items AS (
    SELECT 'column' AS family, c.relname, a.attname AS item,
           coalesce(s.stainherit, c.relkind = 'p') AS inherited,
           coalesce(a.attstattarget = 0, false) AS disabled,
           s.starelid IS NOT NULL AS populated, s AS detail
    FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0
    LEFT JOIN pg_catalog.pg_statistic s ON s.starelid = c.oid AND s.staattnum = a.attnum
    WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
      AND NOT a.attisdropped
    UNION ALL
    SELECT 'expression', c.relname, x.stxname, coalesce(:inherited, c.relkind = 'p'),
           false, (d.stxdexpr[array_lower(d.stxdexpr, 1)]).stanullfrac IS NOT NULL,
           d.stxdexpr[array_lower(d.stxdexpr, 1)]
    FROM pg_catalog.pg_statistic_ext x
    JOIN pg_catalog.pg_class c ON x.stxrelid = c.oid
    LEFT JOIN pg_catalog.pg_statistic_ext_data d ON d.stxoid = x.oid
    WHERE c.relnamespace = 'public'::regnamespace AND x.stxexprs IS NOT NULL
)
SELECT family, relname, item, inherited, disabled, populated, (detail).stanullfrac,
       (detail).stawidth, (detail).stadistinct, v.*
FROM items
CROSS JOIN LATERAL (
    SELECT string_agg(kind::text, ',' ORDER BY kind) AS kinds,
           max(vals) FILTER (WHERE kind = 1) AS common_values,
           max(nums) FILTER (WHERE kind = 1) AS frequencies,
           max(vals) FILTER (WHERE kind = 2) AS histogram,
           max(nums) FILTER (WHERE kind = 3) AS correlation,
           max(vals) FILTER (WHERE kind = 6) AS lengths,
           max(nums) FILTER (WHERE kind = 6) AS empty_fraction,
           max(vals) FILTER (WHERE kind = 7) AS bounds
    FROM (VALUES
        ((detail).stakind1, (detail).stavalues1::text, (detail).stanumbers1::text),
        ((detail).stakind2, (detail).stavalues2::text, (detail).stanumbers2::text),
        ((detail).stakind3, (detail).stavalues3::text, (detail).stanumbers3::text),
        ((detail).stakind4, (detail).stavalues4::text, (detail).stanumbers4::text),
        ((detail).stakind5, (detail).stavalues5::text, (detail).stanumbers5::text)
    ) AS slots(kind, vals, nums)
    WHERE kind > 0
) AS v
ORDER BY family, relname, item, inherited;
COMMIT;
