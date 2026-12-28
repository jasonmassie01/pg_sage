package upgradecheck

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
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
)
SELECT name, value, source, subject, count(*) OVER ()
FROM settings
WHERE name = ANY($2::text[])
  AND (name <> 'standard_conforming_strings' OR
       pg_catalog.lower(pg_catalog.btrim(value)) NOT IN
           ('1', 'on', 'y', 'ye', 'yes', 't', 'tr', 'tru', 'true'))
ORDER BY (source IN ('role', 'role in database', 'database', 'routine')) DESC,
         (source IN ('configuration file', 'command line')) DESC,
         name, subject, source, value
LIMIT $1`

const stringMode = "standard_conforming_strings"

func settingsFor19(ctx context.Context, q pgx.Tx, in input, names []string,
	notes map[string]string) (Check, error) {
	notes[stringMode] = "PostgreSQL 19 requires this setting to be on. Test string " +
		"literals with it enabled, then reset the stored override."
	cols := []string{"name", "setting", "source", "object"}
	rows, total, err := collect(ctx, q, cols, settings19SQL, append(names, stringMode))
	if err != nil {
		return Check{}, err
	}
	out := Check{Rows: rows, Total: total, Status: Pass,
		Reason: "No incompatible settings found for this database or its global roles."}
	if total == 0 {
		return out, nil
	}
	return settings19Verdict(out, in.target, notes), nil
}

// Stored overrides are restored by pg_upgrade, even when another setting
// masks them in this session. Explicit server configuration is a separate
// risk when copied forward. Never imply a provider copies the old config.
func settings19Verdict(out Check, target Target, notes map[string]string) Check {
	out.Status = Warn
	var restore, startup bool
	var issues []string
	seen := map[string]bool{}
	for _, r := range out.Rows {
		name := r["name"]
		r["change"] = notes[name]
		if !seen[name] {
			issues = append(issues, name)
			seen[name] = true
		}
		switch r["source"] {
		case "role", "role in database", "database", "routine":
			restore = true
		case "configuration file", "command line":
			startup = true
		}
	}
	detail := "Review incompatible settings before transferring them to PostgreSQL 19."
	if target.Method == PGUpgrade && restore {
		out.Status = Block
		detail = "Stored settings can stop pg_upgrade during restore even if its check succeeds."
	}
	if startup {
		detail += " Copying the old configuration can prevent startup."
	}
	out.Reason = detail + " Remove or replace " + strings.Join(issues, ", ") +
		" at the listed sources, then rehearse on a copy."
	return out
}
