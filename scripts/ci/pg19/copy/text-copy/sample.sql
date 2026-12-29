CREATE TABLE public.catalog(
    k integer PRIMARY KEY,
    w text NOT NULL,
    app tsvector NOT NULL,
    doc tsvector GENERATED ALWAYS AS (to_tsvector('pg_catalog.simple', w)) STORED
);

WITH words(k,w) AS (
    VALUES
        (1,'café'), (2,'école'), (3,'кино'), (4,'東京'), (5,'alpha'),
        (6,'Ärger'), (7,'Μήλο'), (8,'ízmir'), (9,'straße'), (10,'İstanbul'),
        (11,'château'), (12,'καφέ'), (13,'niño'), (14,'кафе'), (15,'jalapeño'),
        (16,'foo—bar'), (17,'foo€bar'), (18,'foo♥bar'), (19,'foo💡bar'), (20,'foo;bar'),
        (21,'foo。bar'), (22,'foo★bar'), (23,'foo·bar'), (24,'foo²bar'), (25,'foo–bar')
    UNION ALL
    SELECT k, 'filler' || md5(k::text) FROM generate_series(26,800) AS seq(k)
)
INSERT INTO public.catalog(k,w,app)
    SELECT k,w,to_tsvector('pg_catalog.simple',w) FROM words ORDER BY k;

CREATE INDEX words_raw ON public.catalog USING gin(to_tsvector('pg_catalog.simple',w));
CREATE INDEX words_app ON public.catalog USING gin(app);
CREATE INDEX words_doc ON public.catalog USING gin(doc);
ANALYZE public.catalog;
