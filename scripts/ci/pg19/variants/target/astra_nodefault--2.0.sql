CREATE FUNCTION public.astra_nodefault_value() RETURNS integer
    LANGUAGE sql IMMUTABLE AS 'SELECT 2';
