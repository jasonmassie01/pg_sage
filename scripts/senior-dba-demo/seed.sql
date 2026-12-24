BEGIN;
CREATE TABLE public.pilot_ops(region text);
INSERT INTO sage.findings(category,severity,object_type,object_identifier,title,detail)
VALUES ('query_regression','warning','query','queryid:-9223372036854775807',
 'Region report duration increased','{"queryid":-9223372036854775807}');
WITH operation AS (
 SELECT 'CREATE INDEX CONCURRENTLY pilot_ops_region ON public.pilot_ops (region)' ddl,
  'DROP INDEX CONCURRENTLY IF EXISTS "public"."pilot_ops_region"' rollback_sql)
INSERT INTO sage.findings(category,severity,object_type,object_identifier,title,detail,
 recommended_sql,rollback_sql)
 SELECT 'missing_index','warning','index','public.pilot_ops|btree(region)',
 'Check an index on the region column',
 jsonb_build_object('table','public.pilot_ops','ddl',ddl,'drop_ddl',rollback_sql,
 'queryids',jsonb_build_array(-9223372036854775807::bigint),
 'index_fingerprint','btree(region)','hypopg_validated',false),ddl,rollback_sql FROM operation;
INSERT INTO sage.query_rollup_hourly(queryid,hour,calls,exec_ms,
 rows,shared_blks_hit,shared_blks_read,temp_blks_read,temp_blks_written,epoch_break,pairs)
 SELECT -9223372036854775807,date_trunc('hour',now())-i*interval '1 hour',
  100,CASE WHEN i=1 THEN 250 ELSE 100 END,100,100,0,0,0,false,5 FROM generate_series(1,2) i;
INSERT INTO sage.review_trigger(database_name,kind,dedupe_key,detail)
VALUES ('orders','pre_upgrade','demo_27', '{"method":"pg_upgrade","target_major":18}');
COMMIT;
