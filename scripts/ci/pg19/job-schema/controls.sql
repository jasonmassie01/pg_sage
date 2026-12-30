CREATE TABLE public.g7_retained(id int, v int);
INSERT INTO public.g7_retained VALUES (1,7),(2,NULL);
ALTER TABLE public.g7_retained ADD CONSTRAINT nn NOT NULL v NOT VALID;

CREATE TABLE public.g7_corrected(id int, v int);
INSERT INTO public.g7_corrected VALUES (1,7),(2,NULL);
ALTER TABLE public.g7_corrected ADD CONSTRAINT nn NOT NULL v NOT VALID;
UPDATE public.g7_corrected SET v=9 WHERE v IS NULL;

CREATE TABLE public.g7_absent(id int, v int);
INSERT INTO public.g7_absent VALUES (1,7),(2,9);
