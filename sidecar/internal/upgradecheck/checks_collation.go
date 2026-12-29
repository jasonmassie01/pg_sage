package upgradecheck

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ftsProviderMajor is the first major whose full text search and pg_trgm
// use the database's collation provider (not libc) for case folding.
const ftsProviderMajor = 18

var dbCollationSQL = Tag + `SELECT d.datname::text, d.datcollversion::text,
  pg_catalog.pg_database_collation_actual_version(d.oid)::text, count(*) OVER ()
FROM pg_catalog.pg_database d
WHERE d.datname = current_database() AND d.datcollversion IS NOT NULL
  AND d.datcollversion IS DISTINCT FROM pg_catalog.pg_database_collation_actual_version(d.oid)
LIMIT $1`

var icuCollationSQL = Tag + `SELECT c.collname::text, c.collversion::text,
  pg_catalog.pg_collation_actual_version(c.oid)::text,
  pg_catalog.format('%I.%I', n.nspname, c.collname), count(*) OVER ()
FROM pg_catalog.pg_collation c
JOIN pg_catalog.pg_namespace n ON n.oid = c.collnamespace
WHERE c.collprovider = 'i' AND c.collversion IS NOT NULL
  AND c.collversion IS DISTINCT FROM pg_catalog.pg_collation_actual_version(c.oid)
ORDER BY 4
LIMIT $1`

// Match a direct dependency on one of the extension's actual functions.
// The dependent object is an index or a stored generation expression.
const phoneticDependencySQL = `
    SELECT 1 FROM pg_catalog.pg_depend d
    JOIN pg_catalog.pg_proc p ON d.refclassid = 'pg_catalog.pg_proc'::regclass
      AND d.refobjid = p.oid
    JOIN pg_catalog.pg_depend m ON m.classid = d.refclassid AND m.objid = p.oid
      AND m.deptype = 'e' AND m.refclassid = 'pg_catalog.pg_extension'::regclass
    JOIN pg_catalog.pg_extension e ON e.oid = m.refobjid
    WHERE e.extname = 'fuzzystrmatch' AND p.proname IN ('dmetaphone', 'dmetaphone_alt',
        'metaphone', 'soundex', 'difference', 'daitch_mokotoff')`

// The operator class's input type identifies a tsvector key. Its storage
// type may be text or gtsvector. indkey=0 denotes an expression. Also
// check the extension membership of referenced functions and opclasses
// so an unrelated same-named user object is not an upgrade instruction.
// $2 enables the additional PostgreSQL 19 character classification probes.
const textIndexFrom = `FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_class ic ON ic.oid = i.indexrelid
JOIN pg_catalog.pg_namespace n ON n.oid = ic.relnamespace
JOIN pg_catalog.pg_am am ON am.oid = ic.relam
WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname !~ '^pg_(toast|temp_)'
`

const knownTextIndex = `(EXISTS (
    SELECT 1 FROM pg_catalog.pg_opclass oc
    JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_opclass'::regclass
      AND d.objid = oc.oid AND d.deptype = 'e'
      AND d.refclassid = 'pg_catalog.pg_extension'::regclass
    JOIN pg_catalog.pg_extension e ON e.oid = d.refobjid
    WHERE oc.oid = ANY (i.indclass::oid[]) AND e.extname = 'pg_trgm'
      AND oc.opcname IN ('gin_trgm_ops', 'gist_trgm_ops'))
  OR (($2::boolean OR am.amname IN ('gin', 'gist')) AND EXISTS (
    SELECT 1 FROM pg_catalog.generate_subscripts(i.indclass, 1) AS k(n)
    JOIN pg_catalog.pg_opclass oc ON oc.oid = i.indclass[k.n]
    WHERE oc.opcintype = 'pg_catalog.tsvector'::pg_catalog.regtype
      AND i.indkey[k.n] = 0))
  OR ($2::boolean AND EXISTS (
` + phoneticDependencySQL + `
      AND d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = i.indexrelid)))`

var ftsIndexSQL = Tag + `SELECT pg_catalog.format('%I.%I', n.nspname, ic.relname),
  am.amname::text, count(*) OVER ()
` + textIndexFrom + `  AND ` + knownTextIndex + `
ORDER BY 1
LIMIT $1`

// Rebuilding the index on a stored value reads the same stale value.
// Include ordinary application-maintained and stored generated columns,
// even if they are not indexed. Never execute the generation expression.
var storedTextSQL = Tag + `SELECT pg_catalog.format('%I.%I.%I', n.nspname, c.relname, a.attname),
  CASE WHEN a.attgenerated = 's' THEN 'generated'
       WHEN c.relkind = 'm' THEN 'materialized view' ELSE 'column' END, count(*) OVER ()
FROM pg_catalog.pg_attribute a
JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'm') AND a.attnum > 0 AND NOT a.attisdropped
  AND a.attgenerated <> 'v'
  AND (a.atttypid = 'pg_catalog.tsvector'::pg_catalog.regtype
    OR ($2::boolean AND a.attgenerated = 's' AND EXISTS (
      SELECT 1 FROM pg_catalog.pg_attrdef ad
      WHERE ad.adrelid = a.attrelid AND ad.adnum = a.attnum
        AND EXISTS (` + phoneticDependencySQL + `
          AND d.classid = 'pg_catalog.pg_attrdef'::regclass AND d.objid = ad.oid))))
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname !~ '^pg_(toast|temp_)'
ORDER BY 1
LIMIT $1`

// U5 keeps changed collations independent of locale provider changes.
// Failure in one catalog must not discard a risk confirmed in another.
func checkCollations(ctx context.Context, q pgx.Tx, in input) (Check, error) {
	out := Check{Status: Pass, Totals: map[string]int{}}
	var groups [][]Row
	arms := []struct {
		kind, skip string
		cols       []string
		sql        string
		args       []any
	}{
		{"database", dbCollationArm(in), []string{"name", "recorded", "actual"},
			dbCollationSQL, nil},
		{"collation", "", []string{"name", "recorded", "actual", "qualified"},
			icuCollationSQL, nil},
		{"index", ftsIndexArm(in), []string{"name", "access_method"}, ftsIndexSQL,
			[]any{in.target.Major >= 19}},
		{"stored", ftsIndexArm(in), []string{"name", "storage"}, storedTextSQL,
			[]any{in.target.Major >= 19}},
		{"review", ftsIndexArm(in), []string{"name", "object_type"}, textReviewSQL,
			[]any{in.target.Major >= 19}},
	}
	for _, arm := range arms {
		if arm.skip != "" {
			out.Skipped = append(out.Skipped, arm.kind+": "+arm.skip)
			continue
		}
		rows, total, err := readPart(ctx, q, arm.cols, arm.sql, arm.args...)
		if err != nil {
			out.gap("Could not read "+arm.kind+" evidence.", err)
			continue
		}
		out.Total += total
		out.Totals[arm.kind] = total
		for _, r := range rows {
			r["kind"] = arm.kind
		}
		groups = append(groups, rows)
	}
	out.Rows = sampleSources(groups...)
	return textVerdict(out, in), nil
}

func textVerdict(out Check, in input) Check {
	out.inventoryGap = out.Incomplete
	out.Incomplete = out.Incomplete || out.Totals["review"] > 0
	if out.Total > 0 {
		out.Status = Warn
		out.Reason = strings.TrimSpace(collationGuidance(out, in) + " " + out.Reason)
	} else if !out.Incomplete {
		out.Reason = "No matches in the inspected collation and text catalogs."
		if ftsIndexArm(in) == "" {
			out.Reason += " Check indirect and application-maintained text separately."
		}
	}
	return out
}

func collationGuidance(c Check, in input) string {
	var advice []string
	if c.Totals["database"]+c.Totals["collation"] > 0 {
		advice = append(advice, "Collation versions differ. Rebuild dependent indexes "+
			"before recording the new version with REFRESH VERSION.")
	}
	if c.Totals["index"]+c.Totals["stored"]+c.Totals["review"] > 0 {
		advice = append(advice, textBoundary(in.src.major, in.target.Major))
	}
	if c.Totals["stored"] > 0 {
		advice = append(advice, storedGuidance)
	}
	if c.Totals["index"] > 0 {
		advice = append(advice, "Rehearse REINDEX for affected indexes. Compare indexed "+
			"results with a heap scan on the upgraded copy before cutover.")
	}
	if c.Totals["review"] > 0 {
		advice = append(advice, "Some expressions use text inputs. Verify their results on "+
			"an upgraded copy. Catalog dependencies alone cannot establish their behavior.")
	}
	return strings.Join(advice, " ")
}

const storedGuidance = "Compare stored search values with the original expression. " +
	"Recompute stale values and verify again. REINDEX alone cannot refresh them."

func textBoundary(source, target int) string {
	var changes []string
	if source < ftsProviderMajor && target >= ftsProviderMajor {
		changes = append(changes, "PostgreSQL 18 folds case using the database provider "+
			"for full text search and pg_trgm.")
	}
	if source < 19 && target >= 19 {
		changes = append(changes, "PostgreSQL 19 character classification can change "+
			"full text search, trigram and phonetic matches.")
	}
	return strings.Join(changes, " ")
}

func dbCollationArm(in input) string {
	if in.src.major < 15 {
		return "PostgreSQL " + strconv.Itoa(in.src.major) + " records no database " +
			"collation version (datcollversion is PostgreSQL 15+)"
	}
	return ""
}

func ftsIndexArm(in input) string {
	switch {
	case in.target.Major < ftsProviderMajor:
		return "the target is below PostgreSQL 18, which keeps libc case folding for " +
			"full text search and pg_trgm"
	case in.src.locProvider == "c":
		return "the database uses the libc provider"
	case in.src.major >= 19 || in.src.major >= in.target.Major:
		return "this upgrade crosses neither text-processing boundary"
	}
	return ""
}
