package validation

// On 14-17 pg_constraint has no conenforced or table NOT NULL entries.
// A missing server identity disables promotion. No reads of application rows.
const inspectSQL = `/* pg_sage */
SELECT pg_catalog.current_setting('server_version_num')::int / 10000,
       CASE WHEN pg_catalog.has_function_privilege(
                 'pg_catalog.pg_control_system()', 'EXECUTE')
            THEN (pg_catalog.pg_control_system()).system_identifier::text ELSE '' END,
       d.oid, n.oid, t.oid, t.relfilenode, COALESCE(c.oid, 0::oid),
       COALESCE(a.attname::text, ''), COALESCE(a.attnum, 0::smallint),
       COALESCE(a.atttypid, 0::oid),
       CASE WHEN t.relkind='r' THEN pg_catalog.pg_relation_size(t.oid) ELSE 0 END,
       COALESCE(t.relkind='r' AND t.relpersistence='p' AND NOT t.relispartition
         AND am.amname='heap' AND c.contype='n' AND c.conislocal AND c.coninhcount=0
         AND c.conparentid=0 AND pg_catalog.cardinality(c.conkey)=1
         AND pg_catalog.to_jsonb(c)->>'conenforced'='true'
         AND a.attnotnull AND NOT a.attisdropped AND a.attgenerated=''
         AND NOT pg_catalog.pg_is_in_recovery()
         AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i
                         WHERE i.inhrelid=t.oid OR i.inhparent=t.oid), false),
       COALESCE(c.convalidated,false)
FROM pg_catalog.pg_class t
JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
JOIN pg_catalog.pg_database d ON d.datname=pg_catalog.current_database()
LEFT JOIN pg_catalog.pg_am am ON am.oid=t.relam
LEFT JOIN pg_catalog.pg_constraint c ON c.conrelid=t.oid AND c.conname=$3
LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=c.conkey[1]
WHERE n.nspname=$1 AND t.relname=$2`
