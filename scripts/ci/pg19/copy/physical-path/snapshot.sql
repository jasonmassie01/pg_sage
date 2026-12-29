SELECT count(*),
       encode(sha256(convert_to(string_agg(id::text || ':' || v, '|' ORDER BY id),
                                'UTF8')), 'hex'),
       (SELECT string_agg(extname::text || '=' || extversion, ',' ORDER BY extname)
        FROM pg_catalog.pg_extension WHERE extname <> 'plpgsql'),
       public.astra_abort_value(), public.astra_island_value(), public.astra_link_value()
FROM public.sample;
