CREATE VIEW public.astra_leaf AS SELECT 1::int AS n, 'note'::text AS label;
CREATE TABLE public.astra_sheet (n int, label text);
CREATE TABLE public.astra_archive (payload public.astra_leaf);
