package upgradecheck

// A partial predicate or a boolean result need not expose a tsvector key.
// PostgreSQL omits dependencies on pinned functions. Look for direct inputs
// instead, without executing or deparsing the expressions. This identifies
// candidates for comparison, never proof of drift or permission to rebuild.
// NOT MATERIALIZED lets each branch limit pg_depend by its own object IDs.
var textReviewSQL = Tag + `WITH text_inputs AS NOT MATERIALIZED (
  SELECT dep.classid, dep.objid, dep.refobjid, dep.refobjsubid
  FROM pg_catalog.pg_depend dep
  JOIN pg_catalog.pg_attribute a ON a.attrelid = dep.refobjid AND a.attnum = dep.refobjsubid
  WHERE dep.refclassid = 'pg_catalog.pg_class'::regclass AND dep.refobjsubid > 0
    AND NOT a.attisdropped AND (a.attcollation <> 0 OR a.atttypid IN (
      'pg_catalog.json'::regtype, 'pg_catalog.jsonb'::regtype,
      'pg_catalog.tsvector'::regtype, 'pg_catalog.tsquery'::regtype))
)
SELECT name, object_type, count(*) OVER () FROM (
  SELECT pg_catalog.format('%I.%I', n.nspname, ic.relname) AS name,
    CASE WHEN i.indpred IS NOT NULL THEN 'partial index' ELSE 'expression index' END AS object_type
  ` + textIndexFrom + `  AND (i.indpred IS NOT NULL OR i.indexprs IS NOT NULL)
    AND NOT ` + knownTextIndex + `
    AND EXISTS (SELECT 1 FROM text_inputs t
      WHERE t.classid = 'pg_catalog.pg_class'::regclass AND t.objid = i.indexrelid
        AND t.refobjid = i.indrelid)
  UNION ALL
  SELECT pg_catalog.format('%I.%I', n.nspname, c.relname), 'materialized view'
  FROM pg_catalog.pg_class c
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  JOIN pg_catalog.pg_rewrite rw ON rw.ev_class = c.oid AND rw.rulename = '_RETURN'
  WHERE c.relkind = 'm'
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_(toast|temp_)'
    AND EXISTS (SELECT 1 FROM text_inputs t
      WHERE t.classid = 'pg_catalog.pg_rewrite'::regclass AND t.objid = rw.oid
        AND t.refobjid <> c.oid)
  UNION ALL
  SELECT pg_catalog.format('%I.%I.%I', n.nspname, c.relname, a.attname), 'generated column'
  FROM pg_catalog.pg_attrdef ad
  JOIN pg_catalog.pg_class c ON c.oid = ad.adrelid
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  JOIN pg_catalog.pg_attribute a ON a.attrelid = ad.adrelid AND a.attnum = ad.adnum
  WHERE c.relkind = 'r' AND a.attgenerated = 's' AND NOT a.attisdropped
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_(toast|temp_)'
    AND a.atttypid <> 'pg_catalog.tsvector'::regtype
    AND NOT ($2::boolean AND EXISTS (` + phoneticDependencySQL + `
      AND d.classid = 'pg_catalog.pg_attrdef'::regclass AND d.objid = ad.oid))
    AND EXISTS (SELECT 1 FROM text_inputs t
      WHERE t.classid = 'pg_catalog.pg_attrdef'::regclass AND t.objid = ad.oid
        AND t.refobjid = ad.adrelid AND t.refobjsubid <> ad.adnum)
) AS candidates
ORDER BY 1, 2
LIMIT $1`
