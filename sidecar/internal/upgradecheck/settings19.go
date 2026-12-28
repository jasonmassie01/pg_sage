package upgradecheck

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// A connection sees only effective settings. pg_upgrade also restores inactive
// role, database and routine defaults. Read the two shared kinds only for this
// database and global roles. Keep other databases and unrelated settings out
// of the result. An explicitly configured setting can disappear even if
// its value equals the old boot default.
const settings19SQL = Tag + `WITH stored(raw, source, subject) AS (
 SELECT v.raw,
        CASE WHEN s.setrole = 0 THEN 'database'
             WHEN s.setdatabase = 0 THEN 'role' ELSE 'role in database' END,
        CASE WHEN s.setrole = 0 THEN pg_catalog.quote_ident(d.datname)
             WHEN s.setdatabase = 0 THEN pg_catalog.quote_ident(r.rolname)
             ELSE pg_catalog.format('%I in %I', r.rolname, d.datname) END
 FROM pg_catalog.pg_db_role_setting s
 LEFT JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase
 LEFT JOIN pg_catalog.pg_roles r ON r.oid = s.setrole
 CROSS JOIN LATERAL pg_catalog.unnest(s.setconfig) v(raw)
 WHERE s.setdatabase = 0 OR d.datname = pg_catalog.current_database()
 UNION ALL
 SELECT v.raw, 'routine', pg_catalog.format('%I.%I(%s)', n.nspname, p.proname,
        pg_catalog.pg_get_function_identity_arguments(p.oid))
 FROM pg_catalog.pg_proc p
 JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
 CROSS JOIN LATERAL pg_catalog.unnest(p.proconfig) v(raw)
 WHERE p.proconfig IS NOT NULL
), settings(name, value, source, subject) AS (
 SELECT pg_catalog.lower(pg_catalog.split_part(raw, '=', 1)),
        pg_catalog.split_part(raw, '=', 2), source, subject
 FROM stored
 UNION ALL
 SELECT s.name, s.setting, s.source, 'server'
 FROM pg_catalog.pg_settings s
 WHERE s.source NOT IN ('default', 'override', 'database', 'user', 'database user')
   AND NOT (s.source = 'configuration file' AND s.name = ANY($3::text[]))
 UNION ALL
 SELECT f.name, '', 'configuration file', 'server'
 FROM pg_catalog.unnest($3::text[]) f(name)
), risks AS (
 SELECT name, value, source, subject,
        CASE WHEN source IN ('role','role in database','database','routine') THEN 1
             WHEN source IN ('configuration file','command line') THEN 2 ELSE 3 END AS kind
 FROM settings
 WHERE name = ANY($2::text[])
   AND (name <> 'standard_conforming_strings' OR
        pg_catalog.lower(pg_catalog.btrim(value)) NOT IN
            ('1', 'on', 'y', 'ye', 'yes', 't', 'tr', 'tru', 'true'))
), summary AS (
 SELECT pg_catalog.string_agg(DISTINCT name, ', ' ORDER BY name) AS issues,
        pg_catalog.bool_or(kind = 1)::text AS restore,
        pg_catalog.bool_or(kind = 2)::text AS startup
 FROM risks
)
SELECT name, value, source, subject, issues, restore, startup, count(*) OVER ()
FROM risks CROSS JOIN summary
ORDER BY pg_catalog.row_number() OVER (PARTITION BY name, kind ORDER BY source, subject, value),
         kind, name, source, subject, value
LIMIT $1`

const stringMode = "standard_conforming_strings"

// Read the current files independently of this session, including pending
// changes. Count one server setting per name. Never return paths, arbitrary
// file values or parser diagnostics from the privileged view.
const fileSettings19SQL = Tag + `SELECT
 coalesce(pg_catalog.array_agg(DISTINCT pg_catalog.lower(name)) FILTER (
   WHERE pg_catalog.lower(name) = ANY($1::text[])
     AND (pg_catalog.lower(name) <> 'standard_conforming_strings' OR
          pg_catalog.lower(pg_catalog.btrim(setting)) NOT IN
             ('1', 'on', 'y', 'ye', 'yes', 't', 'tr', 'tru', 'true'))), '{}'::text[]),
 coalesce(pg_catalog.bool_or(error IS NOT NULL), false)
FROM pg_catalog.pg_file_settings`

func settingsFor19(ctx context.Context, q pgx.Tx, in input, names []string,
	notes map[string]string) (Check, error) {
	notes[stringMode] = "PostgreSQL 19 requires this setting to be on. Test string " +
		"literals with it enabled, then reset the override."
	names = append(names, stringMode)
	var files []string
	var malformed bool
	fileErr := catalogread.InSavepoint(ctx, q, func(sp pgx.Tx) error {
		return sp.QueryRow(ctx, fileSettings19SQL, names).Scan(&files, &malformed)
	})
	if fileErr != nil {
		files = []string{} // keep effective settings even when the files are hidden
	}
	cols := []string{"name", "setting", "source", "object", "issues", "restore", "startup"}
	rows, total, err := collect(ctx, q, cols, settings19SQL, names, files)
	if err != nil {
		return Check{}, err
	}
	out := Check{Rows: rows, Total: total, Status: Pass}
	if total != 0 {
		out = settings19Verdict(out, in.target, notes)
	}
	if fileErr != nil || malformed {
		out.SQLState = sqlState(fileErr)
		out.Status = worst(out.Status, Unknown)
		if out.Reason != "" {
			out.Reason += " "
		}
		out.Reason += "The server files could not be fully checked. " +
			"Review the startup configuration manually before copying it."
	}
	if out.Status == Pass {
		out.Reason = "No incompatible settings found for this database or its global roles."
	}
	return out, nil
}

// The summary covers every risk before the evidence cap. Show a sample
// for each setting and kind first, even when one setting occurs often.
func settings19Verdict(out Check, target Target, notes map[string]string) Check {
	out.Status = Warn
	summary := out.Rows[0]
	detail := "Review incompatible settings before transferring them to PostgreSQL 19."
	if target.Method == PGUpgrade && summary["restore"] == "true" {
		out.Status = Block
		detail = "Stored settings can stop pg_upgrade during restore even if its check succeeds."
	}
	if summary["startup"] == "true" {
		detail += " Copying the old configuration can prevent startup."
	}
	out.Reason = detail + " Remove or replace " + summary["issues"] +
		" at the listed sources, then rehearse on a copy."
	for _, r := range out.Rows {
		r["change"] = notes[r["name"]]
		delete(r, "issues")
		delete(r, "restore")
		delete(r, "startup")
	}
	return out
}
