package catalogfacts

// CounterColumns walks every direct sequence dependency, including an
// unowned nextval default, and the matching columns of composite foreign
// keys. UNION on the three identities terminates even for cyclic joins.
// No table data or sequence values are accessed in this part of the query.
const CounterColumns = `
WITH RECURSIVE counter_input AS (
  SELECT seqrelid
    FROM pg_catalog.pg_sequence
)` + CounterColumnsFromInput

// CounterColumnsFromInput expects counter_input(seqrelid) from pg_sequence.
// OID ranges bound each array at 4,096 entries. Keep the dependency lookups
// keyed by those OIDs, even with stale catalog statistics. The owner lookup
// tests refclassid outside its index probe to avoid scanning by class alone.
// The column lookup is lateral too. A handful of counters in a large schema
// should never force a scan of every attribute in the database.
const CounterColumnsFromInput = `, batches AS MATERIALIZED (
  SELECT pg_catalog.array_agg(seqrelid ORDER BY seqrelid) AS ids
    FROM counter_input
   GROUP BY seqrelid::bigint / 4096
), roots(seqid,relid,num) AS (
  SELECT owned.objid,owned.refobjid,owned.refobjsubid::int
    FROM batches b
   CROSS JOIN LATERAL (
    SELECT d.objid,d.refobjid,d.refobjsubid,d.refclassid FROM pg_catalog.pg_depend d
     WHERE d.classid='pg_catalog.pg_class'::regclass AND d.objid=ANY(b.ids) AND d.objsubid=0
       AND d.refobjsubid>0 AND d.deptype IN ('a','i')
     OFFSET 0
   ) owned WHERE owned.refclassid='pg_catalog.pg_class'::regclass
  UNION
  SELECT dep.refobjid,ad.adrelid,ad.adnum::int
    FROM batches b
   CROSS JOIN LATERAL (
    SELECT d.refobjid,d.objid,d.classid FROM pg_catalog.pg_depend d
     WHERE d.refclassid='pg_catalog.pg_class'::regclass AND d.refobjid=ANY(b.ids)
       AND d.deptype='n'
     OFFSET 0
   ) dep
    JOIN pg_catalog.pg_attrdef ad ON ad.tableoid=dep.classid AND ad.oid=dep.objid
), edges AS (
  SELECT c.confrelid AS src,c.confkey[k]::int AS srcnum,
         c.conrelid AS dst,c.conkey[k]::int AS dstnum
    FROM pg_catalog.pg_constraint c
   CROSS JOIN LATERAL pg_catalog.generate_subscripts(c.conkey,1) AS k
   WHERE c.contype='f'
), reached(seqid,relid,num) AS (
  SELECT seqid,relid,num FROM roots
  UNION
  SELECT r.seqid,e.dst,e.dstnum FROM reached r
    JOIN edges e ON e.src=r.relid AND e.srcnum=r.num
), keyed AS (
  SELECT DISTINCT r.seqid FROM roots r
    JOIN pg_catalog.pg_index i ON i.indrelid=r.relid AND i.indkey[0]=r.num
   WHERE i.indisunique AND i.indisvalid AND i.indnkeyatts=1
), candidates AS (
  SELECT r.seqid,r.relid AS refobjid,a.attname,
         dn.nspname || '.' || dt.relname || '.' || a.attname AS label,
         COALESCE(NULLIF(t.typbasetype,0),a.atttypid) AS atttypid
    FROM reached r
    JOIN pg_catalog.pg_class dt ON dt.oid=r.relid
    JOIN pg_catalog.pg_namespace dn ON dn.oid=dt.relnamespace
   CROSS JOIN LATERAL (
    SELECT a.attname,a.atttypid FROM pg_catalog.pg_attribute a
     WHERE a.attrelid=r.relid AND a.attnum=r.num AND NOT a.attisdropped
     OFFSET 0
   ) a
    JOIN pg_catalog.pg_type t ON t.oid=a.atttypid
), narrow_counter AS (
  SELECT DISTINCT ON (x.seqid) x.*,(k.seqid IS NOT NULL) AS keyed
    FROM candidates x LEFT JOIN keyed k ON k.seqid=x.seqid
   ORDER BY x.seqid, CASE x.atttypid
       WHEN 'pg_catalog.int2'::regtype THEN 1 WHEN 'pg_catalog.int4'::regtype THEN 2
       WHEN 'pg_catalog.int8'::regtype THEN 3 ELSE 4 END, x.label,x.refobjid,x.attname
)

`
