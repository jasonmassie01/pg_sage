-- Stable, independently reproducible client records, including the routed and local reads.
SELECT 'skew', k, bucket, sibling, sample FROM public.skew ORDER BY k;
SELECT 'bands', k, span FROM public.bands ORDER BY k;
SELECT 'parent', k, bucket, sibling FROM public.parent ORDER BY k;
SELECT 'child', k, bucket, sibling FROM public.child ORDER BY k;
SELECT 'late', k, bucket, sibling FROM public.late ORDER BY k;
SELECT 'unseen', k, bucket FROM public.unseen ORDER BY k;
SELECT 'empty_set', k FROM public.empty_set ORDER BY k;
