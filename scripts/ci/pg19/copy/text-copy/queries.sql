BEGIN;
SET LOCAL jit = off;
SET LOCAL max_parallel_workers_per_gather = 0;

-- Bind the same search text to the explained and observed queries on the quiet copy.
-- Keep ordering outside the scan so a sort or primary-key walk cannot hide the path.
CREATE FUNCTION pg_temp.probe(kind text, mode text) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    stmt text;
    term text := 'foo';
    plan_json jsonb;
    node jsonb;
    child jsonb;
    key_id integer;
    matched integer[] := '{}';
    ids text;
BEGIN
    CASE kind
        WHEN 'raw' THEN stmt := 'SELECT k FROM public.catalog WHERE
            to_tsvector(''pg_catalog.simple'',w) @@ plainto_tsquery(''pg_catalog.simple'',$1)';
        WHEN 'app' THEN stmt := 'SELECT k FROM public.catalog WHERE
            app @@ plainto_tsquery(''pg_catalog.simple'',$1)';
        WHEN 'doc' THEN stmt := 'SELECT k FROM public.catalog WHERE
            doc @@ plainto_tsquery(''pg_catalog.simple'',$1)';
        WHEN 'site' THEN
            term := 'foo OR alpha';
            stmt := 'SELECT k FROM public.catalog WHERE
                app @@ websearch_to_tsquery(''pg_catalog.simple'',$1)';
    END CASE;
    EXECUTE 'EXPLAIN (ANALYZE, FORMAT JSON, COSTS OFF, BUFFERS OFF, TIMING OFF, SUMMARY OFF) '
        || stmt INTO STRICT plan_json USING term;
    node := plan_json #> '{0,Plan}';
    child := node #> '{Plans,0}';
    IF node #> '{Plans,1}' IS NOT NULL OR child #> '{Plans,0}' IS NOT NULL THEN
        RAISE EXCEPTION 'unexpected additional scan nodes';
    END IF;
    FOR key_id IN EXECUTE stmt USING term LOOP
        matched := array_append(matched,key_id);
    END LOOP;
    SELECT coalesce(string_agg(k::text,',' ORDER BY k),'-') INTO ids FROM unnest(matched) AS t(k);
    RETURN concat_ws('|',kind,mode,node->>'Node Type',node->>'Relation Name',
        trim_scale((node->>'Actual Loops')::numeric),trim_scale((node->>'Actual Rows')::numeric),
        coalesce(child->>'Node Type','-'),coalesce(child->>'Index Name','-'),
        coalesce(trim_scale((child->>'Actual Loops')::numeric)::text,'-'),
        coalesce(trim_scale((child->>'Actual Rows')::numeric)::text,'-'),ids);
END;
$$;

SAVEPOINT normal_planner;
SET LOCAL enable_seqscan = on;
SET LOCAL enable_bitmapscan = off;
SET LOCAL enable_indexscan = off;
SET LOCAL enable_indexonlyscan = off;
SELECT pg_temp.probe('raw','heap');
SELECT pg_temp.probe('app','heap');
SELECT pg_temp.probe('doc','heap');

SET LOCAL enable_seqscan = off;
SET LOCAL enable_bitmapscan = on;
SELECT pg_temp.probe('raw','gin');
SELECT pg_temp.probe('app','gin');
SELECT pg_temp.probe('doc','gin');

ROLLBACK TO SAVEPOINT normal_planner;
SELECT pg_temp.probe('site','auto');
ROLLBACK;
