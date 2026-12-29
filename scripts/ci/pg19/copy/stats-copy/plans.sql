-- Three separate, serial scans over the same set of 100 actual matches.
SELECT 'single';
EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF, SUMMARY OFF)
SELECT k FROM public.skew WHERE bucket = 1;
SELECT 'paired';
EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF, SUMMARY OFF)
SELECT k FROM public.skew WHERE bucket = 1 AND sibling = 10;
SELECT 'computed';
EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF, SUMMARY OFF)
SELECT k FROM public.skew WHERE bucket + 10 = 11;
