CREATE OR REPLACE FUNCTION public.astra_abort_value() RETURNS integer
    LANGUAGE sql IMMUTABLE AS 'SELECT 2';
-- This divides by zero only if the previous statement changed the helper.
SELECT 1 / (2 - public.astra_abort_value());
