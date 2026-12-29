SELECT a.name, a.default_version,
       (SELECT string_agg(v.version, ',' ORDER BY v.version)
        FROM pg_catalog.pg_available_extension_versions v WHERE v.name = a.name),
       coalesce(p.path, 'unreachable')
FROM pg_catalog.pg_available_extensions a
JOIN LATERAL pg_catalog.pg_extension_update_paths(a.name) p
     ON p.source = '1.0' AND p.target = '2.0'
WHERE a.name IN ('astra_link', 'astra_island', 'astra_abort')
ORDER BY a.name;
