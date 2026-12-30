package upgradecheck

const textInputTypes = `'pg_catalog.json'::regtype, 'pg_catalog.jsonb'::regtype,
      'pg_catalog.tsvector'::regtype, 'pg_catalog.tsquery'::regtype`

// A partial predicate or a boolean result need not expose a tsvector key.
// PostgreSQL omits dependencies on pinned functions. Look for direct inputs
// instead, without executing or deparsing the expressions. This identifies
// candidates for comparison, never proof of drift or permission to rebuild.
// Follow the defining rules from a function call to its dependent views.
// $4 limits transitive dependencies and partition keys to a physical PG19 move.
// UNION visits each relation OID once even for a cycle or several input columns.
// Sample each kind before the second of any kind so key advice survives the cap.
var textReviewSQL = Tag + `WITH RECURSIVE text_columns AS NOT MATERIALIZED (
  SELECT a.attrelid, a.attnum FROM pg_catalog.pg_attribute a
  WHERE a.attnum > 0 AND NOT a.attisdropped
    AND (a.attcollation <> 0 OR a.atttypid IN (` + textInputTypes + `))
), partition_types(typid) AS (
  -- The document can be a constant and only the search configuration a column.
  -- Include nested domains for partition inputs, visiting each type OID once.
  SELECT t.oid FROM pg_catalog.pg_type t
  WHERE $3::boolean AND $4::boolean
    AND t.oid IN ('pg_catalog.regconfig'::regtype, ` + textInputTypes + `)
  UNION
  SELECT t.oid FROM pg_catalog.pg_type t
  JOIN partition_types base ON base.typid = t.typbasetype
  WHERE t.typtype = 'd'
), text_inputs AS NOT MATERIALIZED (
  SELECT dep.classid, dep.objid, dep.refobjid, dep.refobjsubid
  FROM pg_catalog.pg_depend dep
  JOIN text_columns a ON a.attrelid = dep.refobjid AND a.attnum = dep.refobjsubid
  WHERE dep.refclassid = 'pg_catalog.pg_class'::regclass
), view_rules AS (
  SELECT c.oid AS relid, rw.oid AS ruleid, c.relkind, n.nspname, c.relname
  FROM pg_catalog.pg_class c
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  JOIN pg_catalog.pg_rewrite rw ON rw.ev_class = c.oid AND rw.rulename = '_RETURN'
  WHERE c.relkind IN ('v', 'm')
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_(toast|temp_)'
), phonetic_views(relid) AS (
  SELECT v.relid FROM view_rules v
  WHERE $2::boolean AND EXISTS (` + phoneticDependencySQL + `
    AND d.classid = 'pg_catalog.pg_rewrite'::regclass AND d.objid = v.ruleid)
  UNION
  SELECT v.relid FROM phonetic_views base
  JOIN pg_catalog.pg_depend d ON d.refclassid = 'pg_catalog.pg_class'::regclass
    AND d.refobjid = base.relid AND d.deptype = 'n'
    AND d.classid = 'pg_catalog.pg_rewrite'::regclass
  JOIN view_rules v ON v.ruleid = d.objid
  WHERE $4::boolean
)
SELECT name, object_type, count(*) OVER () FROM (
  SELECT pg_catalog.format('%I.%I', n.nspname, ic.relname) AS name,
    CASE WHEN i.indpred IS NOT NULL THEN 'partial index' ELSE 'expression index' END AS object_type
  ` + textIndexFrom + `  AND (i.indpred IS NOT NULL OR i.indexprs IS NOT NULL)
    AND NOT ` + knownTextIndex + `
    AND $3::boolean AND EXISTS (SELECT 1 FROM text_inputs t
      WHERE t.classid = 'pg_catalog.pg_class'::regclass AND t.objid = i.indexrelid
        AND t.refobjid = i.indrelid)
  UNION ALL
  SELECT pg_catalog.format('%I.%I', v.nspname, v.relname), 'materialized view'
  FROM view_rules v
  WHERE v.relkind = 'm' AND (v.relid IN (SELECT relid FROM phonetic_views)
    OR ($3::boolean AND EXISTS (SELECT 1 FROM text_inputs t
      WHERE t.classid = 'pg_catalog.pg_rewrite'::regclass AND t.objid = v.ruleid
        AND t.refobjid <> v.relid)))
  UNION ALL
  SELECT pg_catalog.format('%I.%I', n.nspname, c.relname), 'partition key'
  FROM pg_catalog.pg_partitioned_table pt
  JOIN pg_catalog.pg_class c ON c.oid = pt.partrelid
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  WHERE $4::boolean AND pt.partexprs IS NOT NULL
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_(toast|temp_)'
    AND (EXISTS (` + phoneticDependencySQL + `
      AND d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = pt.partrelid
      AND d.objsubid = 0 AND d.deptype = 'n')
    OR ($3::boolean AND EXISTS (
      -- Partition columns depend on the parent. A plain key also has one
      -- such edge. Count only extra edges when an expression reuses it.
      SELECT 1 FROM pg_catalog.pg_depend d
      JOIN pg_catalog.pg_attribute a ON a.attrelid = d.objid AND a.attnum = d.objsubid
      WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.refclassid = d.classid
        AND d.objid = pt.partrelid AND d.refobjid = pt.partrelid
        AND d.refobjsubid = 0 AND d.deptype = 'i'
        AND a.attnum > 0 AND NOT a.attisdropped
        AND (a.attcollation <> 0 OR a.atttypid IN (SELECT typid FROM partition_types))
      GROUP BY a.attnum
      HAVING count(*) > pg_catalog.cardinality(
        pg_catalog.array_positions(pt.partattrs::smallint[], a.attnum)))))
  UNION ALL
  SELECT pg_catalog.format('%I.%I.%I', n.nspname, c.relname, a.attname), 'generated column'
  FROM pg_catalog.pg_attrdef ad
  JOIN pg_catalog.pg_class c ON c.oid = ad.adrelid
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  JOIN pg_catalog.pg_attribute a ON a.attrelid = ad.adrelid AND a.attnum = ad.adnum
  WHERE c.relkind = 'r' AND a.attgenerated = 's' AND NOT a.attisdropped
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_(toast|temp_)'
    AND $3::boolean AND a.atttypid <> 'pg_catalog.tsvector'::regtype
    AND NOT ($2::boolean AND EXISTS (` + phoneticDependencySQL + `
      AND d.classid = 'pg_catalog.pg_attrdef'::regclass AND d.objid = ad.oid))
    AND EXISTS (SELECT 1 FROM text_inputs t
      WHERE t.classid = 'pg_catalog.pg_attrdef'::regclass AND t.objid = ad.oid
        AND t.refobjid = ad.adrelid AND t.refobjsubid <> ad.adnum)
) AS candidates
ORDER BY row_number() OVER (PARTITION BY object_type ORDER BY name), 1, 2
LIMIT $1`
