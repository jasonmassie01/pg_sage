-- Small enough for a full sample even at the normal default statistics target.
CREATE TABLE public.skew (k int, bucket int, sibling int, sample int);
INSERT INTO public.skew
SELECT i, b, b * 10, CASE WHEN i % 10 <> 0 THEN i END
FROM generate_series(1, 1000) AS s(i)
CROSS JOIN LATERAL (SELECT CASE WHEN i <= 900 THEN 1 ELSE 2 END AS b) AS initial;
CREATE STATISTICS public.skew_pair (dependencies, ndistinct, mcv)
    ON bucket, sibling FROM public.skew;
CREATE STATISTICS public.skew_expr ON (bucket + 10) FROM public.skew;
ANALYZE public.skew;

-- Invert the dominant pair without refreshing the old column or multivariate samples.
UPDATE public.skew SET bucket = 2, sibling = 20 WHERE k BETWEEN 101 AND 900;
VACUUM (DISABLE_PAGE_SKIPPING) public.skew;

CREATE TABLE public.bands (k int, span int4range);
INSERT INTO public.bands
SELECT i, CASE WHEN i % 5 = 0 THEN 'empty'::int4range ELSE int4range(i, i + 1 + i % 7) END
FROM generate_series(1, 100) AS s(i);
CREATE STATISTICS public.band_expr ON (int4range(k, k + k % 4)) FROM public.bands;
ANALYZE public.bands;

CREATE TABLE public.parent (k int, bucket int, sibling int) PARTITION BY RANGE (k);
CREATE TABLE public.child PARTITION OF public.parent FOR VALUES FROM (1) TO (501);
INSERT INTO public.parent
SELECT i, i % 4, 10 * (i % 4) FROM generate_series(1, 500) AS s(i);
CREATE STATISTICS public.parent_pair (dependencies, ndistinct, mcv)
    ON bucket, sibling FROM public.parent;
CREATE STATISTICS public.child_pair (dependencies, ndistinct, mcv)
    ON bucket, sibling FROM public.child;
ANALYZE public.parent;
ANALYZE public.child;

CREATE TABLE public.late (k int, bucket int, sibling int);
INSERT INTO public.late
SELECT i, i % 2, 10 * (i % 2) FROM generate_series(1, 120) AS s(i);
ALTER TABLE public.late ALTER COLUMN k SET STATISTICS 0;
ANALYZE public.late;
CREATE STATISTICS public.late_pair (dependencies, ndistinct, mcv)
    ON bucket, sibling FROM public.late;

CREATE TABLE public.unseen (k int, bucket int);
INSERT INTO public.unseen SELECT i, i % 3 FROM generate_series(1, 120) AS s(i);
CREATE TABLE public.empty_set (k int);
