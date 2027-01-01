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
 WHERE (s.setdatabase <> 0 OR s.setrole <> 0)
   AND (s.setdatabase = 0 OR d.datname = pg_catalog.current_database())` +
	clusterDefaultsSQL + storedSettingsEnd

// Neither ID identifies an object for a cluster-wide default. A native
// copy can omit the entire row. Check supported defaults too on the 19
// physical path. Only the two known flags need their values. Collapse
// unrecognized settings into one finding without returning names or values.
const clusterDefaultsSQL = `
 UNION ALL
 SELECT DISTINCT CASE
    WHEN k.name IN ('escape_string_warning', 'standard_conforming_strings') THEN
        k.name || CASE WHEN pg_catalog.split_part(v.raw, '=', 2)::boolean
                       THEN '=on' ELSE '=off' END
    WHEN k.name = ANY($2::text[]) OR k.name = 'work_mem' THEN k.name
    ELSE 'other cluster defaults' END,
    'global', 'all roles and databases'
 FROM pg_catalog.pg_db_role_setting s
 CROSS JOIN LATERAL pg_catalog.unnest(s.setconfig) v(raw)
 CROSS JOIN LATERAL (SELECT pg_catalog.lower(pg_catalog.split_part(v.raw, '=', 1))) k(name)
 WHERE s.setdatabase = 0 AND s.setrole = 0 AND ($3::boolean OR k.name = ANY($2::text[]))`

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

// Keep every global advisory visible. At most eleven fit in the first
// rounds of the four-source sample. Preserve an example of each remaining
// incompatible setting before filling the rest of the budget.
const storedSettingsEnd = `
), settings(name, value, source, subject) AS (
 SELECT pg_catalog.lower(pg_catalog.split_part(raw, '=', 1)),
        pg_catalog.split_part(raw, '=', 2), source, subject
 FROM stored
)
SELECT name, value, source, subject, count(*) OVER ()
FROM settings
WHERE (` + incompatibleSetting + `)
   OR (source = 'global' AND name IN ('work_mem', 'other cluster defaults'))
ORDER BY (source = 'global') DESC,
         pg_catalog.row_number() OVER (PARTITION BY name ORDER BY source, subject, value),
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

const clusterSubject = "all roles and databases"
const clusterAdvice19 = "Cluster-wide defaults can disappear during pg_upgrade. " +
	"Compare them on the copy before cutover."
const stringMode = "standard_conforming_strings"
const lockCapacity = "max_locks_per_transaction"
const lockAdvice19 = "The old " + lockCapacity + " value can leave less lock space than " +
	"the PostgreSQL 19 default, so rehearse your peak workload on a copy."

const lockSetting = lockCapacity
const lockReview = "Copying " + lockSetting + " unchanged to PostgreSQL 19 can halve " +
	"shared lock capacity. Review the target setting and rehearse peak workloads on a copy."

// Only a physical upgrade may carry the old server settings into 19.
// This startup parameter cannot be a role, database or routine default.
func serverSettingNames(in input, names []string) []string {
	if in.src.major >= 14 && in.src.major < 19 && in.target.Major == 19 &&
		in.target.Method == PGUpgrade {
		return append(slices.Clone(names), lockCapacity)
	}
	return names
}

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
	server := serverSettingNames(in, names)
	var files []Row
	if in.target.Major >= 19 {
		files = readFiles19(ctx, q, server, &out)
	}
	physical19 := in.target.Major == 19 && in.target.Method == PGUpgrade
	roles, nr, roleErr := readPart(ctx, q, cols, roleSettingsSQL, names, physical19)
	if roleErr != nil {
		out.gap("Could not check role and database defaults.", roleErr)
	}
	routines, nf, routineErr := readPart(ctx, q, cols, routineSettingsSQL, names)
	out.routinesRead = routineErr == nil
	if routineErr != nil {
		out.gap("Could not check routine defaults.", routineErr)
	}
	active, _, activeErr := readPart(ctx, q, cols, effectiveSettingsSQL, server)
	if activeErr != nil {
		out.gap("Could not check effective settings or startup options.", activeErr)
	}
	if in.target.Major >= 19 && roleErr == nil {
		checkInheritedSettings(active, roles, &out)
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

// Clearing a stored default does not change the setting a pooled session
// inherited. Do not mistake the stale value for a restore blocker or use
// it to clear the server's launch options. Database and cluster defaults
// can be matched without knowing which role supplied the value.
func checkInheritedSettings(active, stored []Row, out *Check) {
	var hidden []string
	for _, r := range active {
		name := r["name"]
		if name == stringMode && r["setting"] == "on" {
			continue // effectiveRisks also handles this for session and client values.
		}
		switch r["source"] {
		case "database", "global":
			if slices.ContainsFunc(stored, func(s Row) bool {
				return s["source"] == r["source"] && s["name"] == name
			}) {
				continue
			}
		case "user", "database user":
		default:
			continue
		}
		hidden = append(hidden, name)
	}
	if len(hidden) > 0 {
		out.gap("This connection inherited "+strings.Join(hidden, ", ")+
			". Check the server startup options and repeat on a fresh connection.", nil)
	}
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
			if name == lockCapacity {
				r["setting"] = ""
				out.verifyLockFile = true
				out.gap("The active lock setting has no confirmed file entry. "+
					"Check the settings planned for the next start.", nil)
			}
		case "user", "database user", "database", "global":
			if haveRoles {
				continue
			}
			r["source"] = map[string]string{"user": "role", "database user": "role in database",
				"database": "database", "global": "global"}[source]
			r["object"] = "current connection"
			out.defaultsUnread = true
		}
		risks = append(risks, r)
	}
	return risks
}

// The stored and effective reads have different meanings. A pooled value
// survives a reset. It cannot establish that the default is still stored.
type settingEvidence struct {
	names                     map[string]bool
	connection                []string
	restore, startup, cluster bool
	locks, observations       int
}

func (e *settingEvidence) add(r Row, note string, defaultsUnread, physical19 bool) {
	name, source := r["name"], r["source"]
	if name == lockCapacity {
		e.locks++
		r["change"] = lockReview
		return
	}
	switch source {
	case "role", "role in database", "database", "global":
		if defaultsUnread {
			e.observations++
			r["change"] = "Repeat on a fresh connection before changing any stored default."
			return
		}
		if source == "global" && physical19 {
			e.cluster = true
			e.observations++
			r["change"] = clusterChange19(name)
			return
		}
		e.restore = true
	case "routine":
		e.restore = true
	case "configuration file", "command line":
		e.startup = true
	default:
		e.observations++
		if physical19 && (source == "session" || source == "client") {
			e.connection = append(e.connection, name)
			r["change"] = "Check the application settings for new connections before upgrading."
			return
		}
	}
	e.names[name] = true
	r["change"] = note
}

func clusterChange19(name string) string {
	switch name {
	case "work_mem", "other cluster defaults":
		return "Compare this default on the copy. Reapply it only if needed and supported."
	case "escape_string_warning", "io_workers":
		return "PostgreSQL 19 removed this setting. Do not reapply it on the copy."
	case stringMode:
		return "PostgreSQL 19 requires this setting to be on. Test string literals on the copy."
	default:
		return "PostgreSQL 19 does not accept this name. Check the replacement on the copy."
	}
}

// Server and effective names are bounded by the version-specific list.
// Only the stored groups can exceed the sample. Preserve their exact counts.
func settingVerdict(out *Check, target Target, notes map[string]string, groups ...[]Row) {
	e := settingEvidence{names: make(map[string]bool)}
	physical19 := target.Major == 19 && target.Method == PGUpgrade
	for _, group := range groups {
		for _, r := range group {
			e.add(r, notes[r["name"]], out.defaultsUnread, physical19)
		}
	}
	out.Rows = sampleSources(groups...)
	out.Status = Warn
	if out.defaultsUnread {
		out.Reason += " This connection may have old defaults. Repeat on a fresh connection."
	}
	if len(e.connection) > 0 {
		names := strings.Join(e.connection, ", ")
		out.Reason = strings.TrimSpace(out.Reason + " Check how the application sets " +
			names + " on new connections.")
	}
	if e.cluster {
		out.Title = "Settings to check on PostgreSQL 19"
		out.Reason = strings.TrimSpace(out.Reason + " " + clusterAdvice19)
	}
	if len(e.names) > 0 {
		explainSettings(out, target, e)
	}
	// Count only actions. A global default can disappear during an
	// otherwise successful copy, even when the parameter still exists.
	if out.Status == Block && (e.locks > 0 || e.observations > 0) {
		title := "Stored settings to fix before restore"
		if e.startup {
			title = "Incompatible settings to review before upgrade"
		}
		out.restore = &Blocker{Check: "U6", Title: title, Reason: out.Reason,
			Total: out.Total - e.locks - e.observations}
	}
	if e.locks > 0 {
		out.Title = "Settings and lock capacity for PostgreSQL 19"
		out.Reason = strings.TrimSpace(out.Reason + " " + lockReview)
	}
}

func explainSettings(out *Check, target Target, e settingEvidence) {
	detail := "Review incompatible settings before transferring them to PostgreSQL " +
		strconv.Itoa(target.Major) + "."
	// Earlier renamed settings warrant review. Restore failures were
	// demonstrated for the PostgreSQL 19 boundary.
	if target.Major >= 19 && target.Method == PGUpgrade && e.restore {
		out.Status = Block
		detail = "Stored settings can stop pg_upgrade during restore even if its check succeeds."
	}
	if e.startup {
		detail += " Copying the old configuration can prevent startup."
	}
	where := " at the listed sources"
	if len(e.connection) > 0 {
		where = " at the listed persistent sources"
	}
	if e.cluster {
		where = " at the individual roles, databases or routines shown"
		if e.startup {
			where = " at the listed startup or individual stored sources"
		}
	}
	detail += " Remove or replace " + strings.Join(slices.Sorted(maps.Keys(e.names)), ", ") +
		where + ", then rehearse on a copy."
	out.Reason = strings.TrimSpace(detail + " " + out.Reason)
}
