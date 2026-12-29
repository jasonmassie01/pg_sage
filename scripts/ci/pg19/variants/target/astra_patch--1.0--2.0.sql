CREATE OR REPLACE FUNCTION public.astra_patch_value() RETURNS integer
    LANGUAGE sql IMMUTABLE AS 'SELECT 2';
