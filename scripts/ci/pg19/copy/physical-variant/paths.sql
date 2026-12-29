WITH wanted(pos, name, carried) AS (
    VALUES (1, 'astra_down'::name, '2.0'),
           (2, 'astra_patch'::name, '1.0'),
           (3, 'astra_nodefault'::name, '1.0')
)
SELECT w.name, w.carried, coalesce(a.default_version, '-'),
       coalesce((SELECT string_agg(v.version, ',' ORDER BY v.version)
                 FROM pg_catalog.pg_available_extension_versions v
                 WHERE v.name = w.name), '-'),
       CASE WHEN a.name IS NULL THEN 'missing'
            WHEN a.default_version IS NULL THEN 'no-default'
            WHEN a.default_version = w.carried THEN 'same'
            WHEN p.source IS NULL THEN 'absent'
            ELSE coalesce(p.path, 'unreachable') END
FROM wanted w
LEFT JOIN pg_catalog.pg_available_extensions a ON a.name = w.name
LEFT JOIN LATERAL pg_catalog.pg_extension_update_paths(a.name) p
     ON p.source = w.carried AND p.target = a.default_version
ORDER BY w.pos;
