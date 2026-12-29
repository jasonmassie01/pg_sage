WITH rows_now AS (
    SELECT count(*) AS n, string_agg(id || ':' || v, ',' ORDER BY id) AS contents
    FROM public.items
)
SELECT pg_backend_pid(), pg_current_xact_id(), n,
       encode(sha256(convert_to(contents, 'UTF8')), 'hex'), contents,
       i.xmin, i.ctid, EXISTS (
           SELECT FROM pg_catalog.pg_locks
           WHERE pid = pg_backend_pid() AND locktype = 'relation'
             AND relation = 'public.items'::regclass AND mode = 'RowExclusiveLock' AND granted
       )
FROM rows_now CROSS JOIN public.items AS i WHERE i.id = 1;
