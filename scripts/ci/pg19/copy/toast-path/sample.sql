-- The two text widths ask different questions. Only the large input should compress.
CREATE TABLE public.originals (
    id integer NOT NULL,
    body text NOT NULL,
    tiny text NOT NULL
);
CREATE TABLE public.probes (
    route text NOT NULL,
    id integer NOT NULL,
    ordinary text NOT NULL,
    declared_p text COMPRESSION pglz NOT NULL,
    declared_l text COMPRESSION lz4 NOT NULL,
    tiny text NOT NULL
);
INSERT INTO public.originals
SELECT i, repeat('receipt-' || lpad(i::text, 2, '0') || '/', 1024),
       '.' || lpad(i::text, 2, '0')
FROM generate_series(1, 20) AS s(i);
