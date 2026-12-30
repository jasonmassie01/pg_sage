package upgradecheck

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// Role and database defaults are shared. Include only this database and
// global roles. A routine belongs to the connected database. Query them
// separately so a permission gap in one does not hide the other.
const storedSettingsStart = Tag + `WITH stored(raw, source, subject) AS (
`

const roleSettingsSQL = storedSettingsStart + ` SELECT v.raw,
        CASE WHEN s.setrole = 0 THEN 'database'
             WHEN s.setdatabase = 0 THEN 'role' ELSE 'role in database' END,
        CASE WHEN s.setrole = 0 THEN pg_catalog.quote_ident(d.datname)
             WHEN s.setdatabase = 0 THEN pg_catalog.quote_ident(r.rolname)
             ELSE pg_catalog.format('%I in %I', r.rolname, d.datname) END
 FROM pg_catalog.pg_db_role_setting s
 LEFT JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase
 LEFT JOIN pg_catalog.pg_roles r ON r.oid = s.setrole
 CROSS JOIN LATERAL pg_catalog.unnest(s.setconfig) v(raw)
 WHERE s.setdatabase = 0 OR d.datname = pg_catalog.current_database()` + storedSettingsEnd

// Live sessions can leave visible pg_proc rows that disappear at disconnect.
// Exclude our own and other sessions' temporary namespaces before sampling.
const routineSettingsSQL = storedSettingsStart + ` SELECT v.raw, 'routine',
        pg_catalog.format('%I.%I(%s)', n.nspname, p.proname,
        pg_catalog.pg_get_function_identity_arguments(p.oid))
 FROM pg_catalog.pg_proc p
 JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
 CROSS JOIN LATERAL pg_catalog.unnest(p.proconfig) v(raw)
 WHERE p.proconfig IS NOT NULL
   AND n.oid <> pg_catalog.pg_my_temp_schema()
   AND NOT pg_catalog.pg_is_other_temp_schema(n.oid)` + storedSettingsEnd

// Return one example of each incompatible setting before filling the
// sample. Each read is limited to the small, version-specific name list.
const storedSettingsEnd = `
), settings(name, value, source, subject) AS (
 SELECT pg_catalog.lower(pg_catalog.split_part(raw, '=', 1)),
        pg_catalog.split_part(raw, '=', 2), source, subject
 FROM stored
)
SELECT name, value, source, subject, count(*) OVER ()
FROM settings
WHERE ` + incompatibleSetting + `
ORDER BY pg_catalog.row_number() OVER (PARTITION BY name ORDER BY source, subject, value),
         name, source, subject, value
LIMIT $1`

const incompatibleSetting = `name = ANY($2::text[])
 AND (name <> 'standard_conforming_strings' OR
      pg_catalog.lower(pg_catalog.btrim(value)) NOT IN
          ('1', 'on', 'y', 'ye', 'yes', 't', 'tr', 'tru', 'true'))`

const effectiveSettingsSQL = Tag + `SELECT s.name, s.setting, s.source, 'server', count(*) OVER ()
 FROM pg_catalog.pg_settings s
 WHERE s.name = ANY($2::text[]) AND s.source NOT IN ('default', 'override')
 ORDER BY s.name LIMIT $1`

const stringMode = "standard_conforming_strings"

const lockSetting = "max_locks_per_transaction"
const lockReview = "Copying " + lockSetting + " unchanged to PostgreSQL 19 can halve " +
	"shared lock capacity. Review the target setting and rehearse peak workloads on a copy."

// Read the current files independently of this session, including pending
// changes. Count one server setting per name. Never return paths, arbitrary
// file values or parser diagnostics from the privileged view.
const fileSettings19Fields = Tag + `SELECT
 coalesce(pg_catalog.array_agg(DISTINCT name) FILTER (
   WHERE name = ANY($1::text[])
     AND (name <> 'standard_conforming_strings' OR
          pg_catalog.lower(pg_catalog.btrim(setting)) NOT IN
             ('1', 'on', 'y', 'ye', 'yes', 't', 'tr', 'tru', 'true'))), '{}'::text[]),
 coalesce(pg_catalog.bool_or(error IS NOT NULL), false)`

// Configuration names are ASCII tokens. Use one C-locale spelling for
// matching, deduplication and missing-value checks in both file readers.
const fileSettings19From = `
FROM (SELECT pg_catalog.lower(name COLLATE pg_catalog."C") AS name, setting, error
      FROM pg_catalog.pg_file_settings) AS file_settings`

const fileSettings19SQL = fileSettings19Fields + fileSettings19From

func settingSources(ctx context.Context, q pgx.Tx, in input, names []string,
	notes map[string]string) Check {
	out := Check{Status: Pass}
	cols := []string{"name", "setting", "source", "object"}
	// A startup option can pin even the old default of 64. Keep the name
	// out of stored defaults and routines.
	serverNames := names
	if in.target.Method == PGUpgrade && in.target.Major == 19 &&
		in.src.major >= 14 && in.src.major < 19 {
		serverNames = append(serverNames, lockSetting)
	}
	var files []Row
	if in.target.Major >= 19 {
		files = readFiles19(ctx, q, serverNames, &out)
	}
	roles, nr, roleErr := readPart(ctx, q, cols, roleSettingsSQL, names)
	if roleErr != nil {
		out.gap("Could not check role and database defaults.", roleErr)
	}
	routines, nf, routineErr := readPart(ctx, q, cols, routineSettingsSQL, names)
	out.routinesRead = routineErr == nil
	if routineErr != nil {
		out.gap("Could not check routine defaults.", routineErr)
	}
	active, _, activeErr := readPart(ctx, q, cols, effectiveSettingsSQL, serverNames)
	if activeErr != nil {
		out.gap("Could not check effective settings or startup options.", activeErr)
	}
	effective := effectiveRisks(active, files, roleErr == nil, &out)
	out.Total = nr + nf + len(files) + len(effective)
	if out.Total > 0 {
		settingVerdict(&out, in.target, notes, roles, routines, files, effective)
	} else if out.Status == Pass {
		out.Reason = "No incompatible settings found for this database or its global roles."
	}
	return out
}

func readFiles19(ctx context.Context, q pgx.Tx, names []string, out *Check) []Row {
	var files []string
	var malformed bool
	err := catalogread.InSavepoint(ctx, q, func(sp pgx.Tx) error {
		return sp.QueryRow(ctx, fileSettings19SQL, names).Scan(&files, &malformed)
	})
	if err != nil || malformed {
		out.gap("The server files could not be fully checked. "+
			"Review the startup configuration manually before copying it.", err)
	}
	if err != nil {
		return nil
	}
	var rows []Row
	for _, name := range files {
		rows = append(rows, Row{"name": name, "setting": "", "source": "configuration file",
			"object": "server"})
	}
	return rows
}

// A database or session default can shadow a postmaster -c option. File
// visibility and RESET only describe the files and this session respectively.
// Do not count the effective copy of a stored or file setting a second time.
func effectiveRisks(active, files []Row, haveRoles bool, out *Check) []Row {
	var risks []Row
	for _, r := range active {
		name, source := r["name"], r["source"]
		if name == stringMode && r["setting"] == "on" {
			if source != "configuration file" && source != "command line" {
				out.gap("This connection can hide a server override. Check the startup options "+
					"for standard_conforming_strings=off before transferring them.", nil)
			}
			continue
		}
		switch source {
		case "configuration file":
			if slices.ContainsFunc(files, func(f Row) bool { return f["name"] == name }) {
				continue
			}
		case "user", "database user", "database":
			if haveRoles {
				continue
			}
			r["source"] = map[string]string{"user": "role", "database user": "role in database",
				"database": "database"}[source]
			r["object"] = "current connection"
		}
		risks = append(risks, r)
	}
	return risks
}

// Each probe lists its distinct names first. Summarize all four independent
// samples before imposing the final cross-source cap.
func settingVerdict(out *Check, target Target, notes map[string]string, groups ...[]Row) {
	issues := make(map[string]bool)
	var restore, startup, locks bool
	for _, group := range groups {
		for _, r := range group {
			if r["name"] == lockSetting {
				// Still accepted at startup. Keep it out of the removal list.
				r["change"] = lockReview
				locks = true
				continue
			}
			issues[r["name"]] = true
			r["change"] = notes[r["name"]]
			switch r["source"] {
			case "role", "role in database", "database", "routine":
				restore = true
			case "configuration file", "command line":
				startup = true
			}
		}
	}
	out.Rows = sampleSources(groups...)
	out.Status = Warn
	if locks {
		out.Title = "Settings and lock capacity for PostgreSQL 19"
		out.Reason = strings.TrimSpace(lockReview + " " + out.Reason)
	}
	if len(issues) == 0 {
		return
	}
	detail := "Review incompatible settings before transferring them to PostgreSQL " +
		strconv.Itoa(target.Major) + "."
	// Earlier renamed settings warrant review. Restore failures were
	// demonstrated for the PostgreSQL 19 boundary.
	if target.Major >= 19 && target.Method == PGUpgrade && restore {
		out.Status = Block
		detail = "Stored settings can stop pg_upgrade during restore even if its check succeeds."
	}
	if startup {
		detail += " Copying the old configuration can prevent startup."
	}
	detail += " Remove or replace " + strings.Join(slices.Sorted(maps.Keys(issues)), ", ") +
		" at the listed sources, then rehearse on a copy."
	out.Reason = strings.TrimSpace(detail + " " + out.Reason)
}
