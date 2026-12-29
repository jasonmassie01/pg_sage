CREATE FUNCTION public.astra_abort_value() RETURNS integer
    LANGUAGE sql IMMUTABLE AS 'SELECT 2';
