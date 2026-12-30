package upgradecheck

// The server uses the leaf's identity even if a publication sends changes
// as the partition root. With FULL, any explicit column list is incompatible,
// including an explicit list of every column. See publicationcmds.c.
const publicationHead = Tag + `WITH RECURSIVE writing AS MATERIALIZED (
  SELECT p.oid, p.pubupdate, p.pubdelete, p.pubviaroot, p.puballtables, `

// On 15–17 the generated-column policy does not exist. A NULL flag means
// neither generated-column rule applies. Only these fixed fragments vary.
func fullPublicationSQL(major int) string {
	policy := "NULL::boolean"
	if major >= 18 {
		policy = "(p.pubgencols = 's')"
	}
	return publicationHead + policy + publicationMembers + publicationFailures
}

const publicationMembers = ` AS sends_stored
  FROM pg_catalog.pg_publication p
  WHERE p.pubupdate OR p.pubdelete
), leaves AS MATERIALIZED (
  SELECT c.oid, c.relnamespace, c.relispartition,
    pg_catalog.format('%I.%I', n.nspname, c.relname) AS name
  FROM pg_catalog.pg_class c
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  WHERE EXISTS (SELECT FROM writing)
    AND c.relkind = 'r' AND c.relpersistence = 'p' AND c.relreplident = 'f'
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_(toast|temp_)'
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend d
      WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid
        AND d.deptype = 'e')
), lineage(leaf, member, ns, child, depth) AS (
  SELECT oid, oid, relnamespace, relispartition, 0 FROM leaves
  UNION ALL
  SELECT l.leaf, c.oid, c.relnamespace, c.relispartition, l.depth + 1
  FROM lineage l
  -- Publisher ancestry stops as soon as phase one of a detach commits.
  JOIN pg_catalog.pg_inherits i ON l.child AND i.inhrelid = l.member AND NOT i.inhdetachpending
  JOIN pg_catalog.pg_class c ON c.oid = i.inhparent
), effective AS (
  SELECT DISTINCT ON (l.leaf, p.oid) l.leaf, p.pubupdate, p.pubdelete, p.sends_stored,
    (p.pubviaroot OR l.depth = 0) AND r.prattrs IS NOT NULL AS listed
  FROM (
    SELECT leaf, member, ns, depth, max(depth) OVER (PARTITION BY leaf) AS top_depth
    FROM lineage
  ) l CROSS JOIN writing p
  LEFT JOIN pg_catalog.pg_publication_rel r ON r.prpubid = p.oid AND r.prrelid = l.member
  LEFT JOIN pg_catalog.pg_publication_namespace s ON s.pnpubid = p.oid AND s.pnnspid = l.ns
  -- An all-tables publication may exclude the top table on PG19.
  WHERE (p.puballtables AND l.depth = l.top_depth AND r.prrelid IS NULL)
    OR (NOT p.puballtables AND (r.prrelid IS NOT NULL OR s.pnnspid IS NOT NULL))
  ORDER BY l.leaf, p.oid, CASE WHEN p.pubviaroot THEN -l.depth ELSE l.depth END
)`

const publicationFailures = `, causes AS (
  SELECT e.leaf, why.detail,
    pg_catalog.bool_or(e.pubupdate) AS updates, pg_catalog.bool_or(e.pubdelete) AS deletes
  FROM effective e
  CROSS JOIN LATERAL (VALUES
    (e.listed, 'an explicit publication column list'),
    -- With a list the server rejects FULL at the list check. The list may
    -- itself include the generated column, regardless of the default policy.
    (NOT e.listed AND NOT e.sends_stored AND EXISTS (SELECT FROM pg_catalog.pg_attribute a
      WHERE a.attrelid = e.leaf AND NOT a.attisdropped AND a.attgenerated = 's'),
      'an unpublished stored generated column'),
    (e.sends_stored IS NOT NULL AND EXISTS (SELECT FROM pg_catalog.pg_attribute a
      WHERE a.attrelid = e.leaf AND NOT a.attisdropped AND a.attgenerated = 'v'),
      'a virtual generated column')
  ) AS why(applies, detail)
  WHERE why.applies
  GROUP BY e.leaf, why.detail
)
SELECT t.name, 'full'::text,
  pg_catalog.string_agg(pg_catalog.concat_ws(' and ', CASE WHEN updates THEN 'UPDATE' END,
    CASE WHEN deletes THEN 'DELETE' END) || ' can fail with ' || detail || '.',
    ' ' ORDER BY detail COLLATE "C"),
  count(*) OVER ()
FROM causes c JOIN leaves t ON t.oid = c.leaf
GROUP BY t.oid, t.name
ORDER BY t.name COLLATE "C", t.oid
LIMIT $1`
