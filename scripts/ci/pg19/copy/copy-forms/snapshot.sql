WITH rows_now AS (
    SELECT count(*) AS n,
           string_agg(id || ':' || coalesce(a::text, 'N') || ':' || coalesce(b::text, 'N'),
                      ',' ORDER BY id) AS contents
    FROM public.items
)
SELECT n, encode(sha256(convert_to(contents, 'UTF8')), 'hex'), contents, i.xmin, i.ctid
FROM rows_now CROSS JOIN public.items AS i WHERE i.id = 0;
