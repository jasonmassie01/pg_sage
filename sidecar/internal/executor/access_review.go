package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AccessReport offers instructions only. The executor cannot apply these
// grants. Privileges are checked on the acting pool, never on the monitor.
type AccessReport struct {
	Code     string `json:"code"`
	Reason   string `json:"reason"`
	Fix      string `json:"fix"`
	Script   string `json:"script,omitempty"`
	TakeBack string `json:"take_back,omitempty"`
}

type accessFacts struct {
	role, owner, schema, table                                  string
	version                                                     int
	owns, dbOwner, create, maintain, unsafeOwner, member, usage bool
}

const accessSQL = `/* pg_sage access */
	SELECT current_user::text,o.rolname,n.nspname,c.relname,
		current_setting('server_version_num')::int,
		pg_catalog.pg_has_role(current_user,c.relowner,'USAGE'),
		pg_catalog.pg_has_role(current_user,d.datdba,'USAGE'),
		pg_catalog.has_schema_privilege(current_user,n.oid,'CREATE'),
		CASE WHEN current_setting('server_version_num')::int>=170000 THEN
			pg_catalog.has_table_privilege(current_user,c.oid,'MAINTAIN') ELSE false END,
		(o.rolsuper OR o.rolcreaterole OR o.rolbypassrls OR o.rolreplication OR c.relrowsecurity OR
		 EXISTS(SELECT FROM pg_catalog.pg_roles a WHERE
		 (a.rolsuper OR a.rolcreaterole OR a.rolbypassrls OR a.rolreplication OR
		  a.rolname IN ('rds_superuser','cloudsqlsuperuser','alloydbsuperuser',
			'azure_pg_admin','neon_superuser')) AND pg_catalog.pg_has_role(o.oid,a.oid,'MEMBER'))),
		pg_catalog.pg_has_role(current_user,c.relowner,'MEMBER'),
		pg_catalog.has_schema_privilege(current_user,n.oid,'USAGE')
	FROM pg_catalog.pg_class t LEFT JOIN pg_catalog.pg_index i ON i.indexrelid=t.oid
	JOIN pg_catalog.pg_class c ON c.oid=COALESCE(i.indrelid,t.oid)
	JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
	JOIN pg_catalog.pg_roles o ON o.oid=c.relowner
	JOIN pg_catalog.pg_database d ON d.datname=current_database()
	WHERE t.oid=$1 AND c.relkind IN ('r','p','m')`

func unverifiedAccess() *AccessReport {
	return &AccessReport{Code: "access_unverified",
		Reason: "pg_sage could not confirm access to this target.",
		Fix:    "Refresh the issue and check that the target and acting role still exist."}
}

// ReviewAccess covers the table actions and session signals for which a
// missing right would consume an approval or cause a silent maintenance skip.
// Other operations retain their own provider or contract-specific checks.
func (e *Executor) ReviewAccess(ctx context.Context, sql string) *AccessReport {
	if e == nil || e.permissions == nil {
		return nil
	}
	action := ActionTypeForSQL(sql)
	switch action {
	case "vacuum_table", "analyze_table", "set_table_autovacuum", ActionTypeSetColumnStatistics,
		"create_statistics", "create_index_concurrently", "drop_unused_index",
		"reindex_concurrently", ActionTypeReplaceIndex, "cancel_backend", "terminate_backend":
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	db := e.actionDB()
	if db == nil {
		return unverifiedAccess()
	}
	if _, pid, ok := parseBackendSignal(sql); ok {
		return e.reviewSignalAccess(ctx, pid)
	}
	if action == "analyze_table" && !SingleAnalyze(sql) {
		return unverifiedAccess()
	}
	var t effectTarget
	var err error
	if action == "set_table_autovacuum" || action == ActionTypeSetColumnStatistics {
		t, err = readMaintenanceRelation(ctx, db, maintenanceTable(sql))
	} else {
		t, err = readEffectTarget(ctx, db, sql)
	}
	if err != nil || t.TableOID == 0 {
		return unverifiedAccess()
	}
	var f accessFacts
	err = db.QueryRow(ctx, accessSQL, t.TableOID).Scan(&f.role, &f.owner, &f.schema, &f.table,
		&f.version, &f.owns, &f.dbOwner, &f.create, &f.maintain, &f.unsafeOwner, &f.member, &f.usage)
	if err != nil {
		return unverifiedAccess()
	}
	report := f.advice(action)
	if action == "create_index_concurrently" {
		f.indexOwnerAdvice(ctx, db, sql, t, report)
	}
	return report
}

func (e *Executor) reviewSignalAccess(ctx context.Context, pid int) *AccessReport {
	var allowed, admin bool
	err := e.actionDB().QueryRow(ctx, `SELECT r.rolsuper,
		pg_catalog.pg_has_role(current_user,r.oid,'USAGE') OR
		pg_catalog.pg_has_role(current_user,'pg_signal_backend','USAGE')
		FROM pg_catalog.pg_stat_activity a JOIN pg_catalog.pg_roles r ON r.oid=a.usesysid
		WHERE a.pid=$1 AND a.backend_type='client backend'`, pid).Scan(&admin, &allowed)
	if err != nil {
		return unverifiedAccess()
	}
	if admin || !allowed {
		return &AccessReport{Code: "missing_privilege",
			Reason: "This session needs an administrator's review.",
			Fix:    "Ask its owner to stop the work. Check the current session before taking action."}
	}
	return nil
}

func (f accessFacts) advice(action string) *AccessReport {
	upkeep := action == "analyze_table" || action == "vacuum_table"
	canMaintain := upkeep || action == "reindex_concurrently"
	needsCreate := action == "create_statistics" || action == "create_index_concurrently" ||
		action == "drop_unused_index" || action == ActionTypeReplaceIndex
	allowed := f.owns || (upkeep && f.dbOwner) || (canMaintain && f.maintain)
	if allowed && (!needsCreate || f.create) && f.usage {
		return nil
	}
	table := pgx.Identifier{f.schema, f.table}.Sanitize()
	role := pgx.Identifier{f.role}.Sanitize()
	schema := pgx.Identifier{f.schema}.Sanitize()
	report := &AccessReport{Code: "missing_privilege",
		Reason: fmt.Sprintf("The acting role %s needs access to %s.", role, table),
		Fix:    "Ask the administrator to review this grant in the target database."}
	var grant, revoke []string
	add := func(what string) {
		grant = append(grant, "GRANT "+what+" TO "+role+";")
		revoke = append([]string{"REVOKE " + what + " FROM " + role + ";"}, revoke...)
	}
	if !f.usage {
		add("USAGE ON SCHEMA " + schema)
	}
	if !allowed {
		switch {
		case canMaintain && f.version >= maintainMinVersion:
			add("MAINTAIN ON TABLE " + table)
		case f.unsafeOwner || f.member || f.owner == "" || strings.HasPrefix(f.owner, "pgsage_idx_"):
			report.Fix = "Ask an administrator to perform the change or review a dedicated " +
				"table owner role. Do not grant an administrator role to pg_sage."
			return report
		default:
			report.Fix = "Owner membership allows reading, changing and dropping every object " +
				"that owner controls. Ask an administrator to review the full scope first."
			add(pgx.Identifier{f.owner}.Sanitize())
		}
	}
	if needsCreate && !f.create {
		add("CREATE ON SCHEMA " + schema)
	}
	report.Script, report.TakeBack = accessScript(grant), accessScript(revoke)
	return report
}

func accessScript(lines []string) string {
	return "BEGIN;\nSET LOCAL lock_timeout = '2s';\n" + strings.Join(lines, "\n") + "\nCOMMIT;"
}
