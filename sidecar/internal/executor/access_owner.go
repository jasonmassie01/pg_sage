package executor

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only offer an administrator-reviewed transfer for a named, unambiguous
// build. Stored names also appear as literals inside a dollar-quoted block.
// Reject unsupported spellings instead of trying to escape nested SQL.
var ownerName = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]{0,62}$`)
var ownerBuild = regexp.MustCompile(`(?i)^CREATE\s+INDEX\s+CONCURRENTLY\s+` +
	`(?:IF\s+NOT\s+EXISTS\s+)?"?[a-z_][a-z_0-9]*"?\s+ON\s+"?public"?\s*\.`)

// The transfer script is reviewed and tested on these majors only. Role
// membership rules change between majors, so a new one is added by hand.
const (
	ownerTransferMinVersion   = 140000
	ownerTransferUntilVersion = 200000
)

func eligibleIndexOwner(sql string, t effectTarget, f accessFacts) (string, bool) {
	if t.Kind != "index" || t.TableOID == 0 || t.DatabaseOID == 0 || t.Present ||
		f.version < ownerTransferMinVersion || f.version >= ownerTransferUntilVersion ||
		!f.unsafeOwner || f.owns || f.member || f.schema != "public" || f.owner == f.role {
		return "", false
	}
	sql = strings.TrimSuffix(strings.TrimSpace(sql), ";")
	if !ownerBuild.MatchString(sql) || strings.Contains(sql, ";") || hasSQLComment(sql) {
		return "", false
	}
	schema, table, index, _, ok := parsedIndex(sql)
	if !ok || schema != "public" || table != f.table {
		return "", false
	}
	for _, v := range []string{index, f.role, f.owner, f.table} {
		if !ownerName.MatchString(v) || strings.HasPrefix(strings.ToLower(v), "pg_") {
			return "", false
		}
	}
	return index, true
}

type ownerPlan struct {
	f                             accessFacts
	t                             effectTarget
	database, index, dedicated    string
	actorOID, adminOID, schemaOID uint32
}

// Review and the copied script share these exact conditions. No object in
// an inheritance tree, protected by a policy, or belonging to an extension
// can change hands. Reject provider administrators and elevated memberships.
const ownerScopeSQL = `
 FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_catalog.pg_roles o ON o.oid=c.relowner
 JOIN pg_catalog.pg_database d ON d.datname=pg_catalog.current_database()
 CROSS JOIN pg_catalog.pg_roles a
 WHERE n.nspname='public' AND c.relkind='r' AND c.relpersistence='p'
 AND NOT (c.relispartition OR c.relrowsecurity OR c.relforcerowsecurity)
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid=c.oid)
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits WHERE c.oid IN (inhparent,inhrelid))
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend x
  WHERE x.classid='pg_catalog.pg_class'::pg_catalog.regclass AND x.deptype IN ('e','x')
   AND (x.objid=c.oid OR EXISTS(SELECT FROM pg_catalog.pg_depend y
    WHERE y.classid=x.classid AND y.objid=x.objid AND y.deptype IN ('a','i')
    AND y.refclassid=x.classid AND y.refobjid=c.oid)))
 AND a.rolcanlogin AND NOT EXISTS(SELECT FROM pg_catalog.pg_auth_members WHERE roleid=a.oid)
 AND (a.rolinherit OR pg_catalog.current_setting('server_version_num')::int>=160000)
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles b WHERE
   (b.rolsuper OR b.rolbypassrls OR b.rolcreaterole OR b.rolcreatedb OR b.rolreplication
    OR b.rolname IN ('rds_superuser','cloudsqlsuperuser','alloydbsuperuser',
     'azure_pg_admin','neon_superuser','pg_read_server_files','pg_write_server_files',
     'pg_execute_server_program'))
   AND pg_catalog.pg_has_role(a.oid,b.oid,'MEMBER'))`

const ownerReviewSQL = `/* pg_sage access */ SELECT d.datname,a.oid,o.oid,n.oid` + ownerScopeSQL + `
 AND d.oid=$1 AND c.oid=$2 AND c.relname=$3 AND o.rolsuper AND o.rolname=$4
 AND a.rolname=current_user AND a.rolname=$5
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_class WHERE relnamespace=n.oid AND relname=$6)
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname=$7)`

func (f accessFacts) indexOwnerAdvice(ctx context.Context, db *pgxpool.Pool, sql string,
	t effectTarget, report *AccessReport) {
	index, ok := eligibleIndexOwner(sql, t, f)
	if !ok || report == nil {
		return
	}
	p := ownerPlan{f: f, t: t, index: index,
		dedicated: fmt.Sprintf("pgsage_idx_%d_%d", t.DatabaseOID, t.TableOID)}
	err := db.QueryRow(ctx, ownerReviewSQL, t.DatabaseOID, t.TableOID, f.table,
		f.owner, f.role, index, p.dedicated).Scan(&p.database, &p.actorOID, &p.adminOID, &p.schemaOID)
	if err != nil || !ownerName.MatchString(p.database) ||
		p.actorOID == 0 || p.adminOID == 0 || p.schemaOID == 0 {
		return
	}
	report.Fix = "Ask the current administrator owner to review this transfer. " +
		"It briefly blocks the table and allows reading, changing or dropping it and its " +
		"owned sequences. The acting role can create objects anywhere in public. " +
		"Taking access back leaves the new non-login owner in place. " +
		"Review any objects or grants made while access was active."
	report.Script, report.TakeBack = p.scripts()
}

func (p ownerPlan) scripts() (string, string) {
	role := pgx.Identifier{p.dedicated}.Sanitize()
	actor := pgx.Identifier{p.f.role}.Sanitize()
	member := "GRANT " + role + " TO " + actor
	give := []string{"SET LOCAL statement_timeout = '10s';", p.guard(false),
		"CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE " +
			"NOINHERIT NOREPLICATION NOBYPASSRLS;",
		`GRANT USAGE, CREATE ON SCHEMA "public" TO ` + role + ";",
		"ALTER TABLE " + pgx.Identifier{"public", p.f.table}.Sanitize() + " OWNER TO " + role + ";"}
	if p.f.version >= 160000 {
		give = append(give, member+" WITH INHERIT TRUE;", member+" WITH SET FALSE;")
	} else {
		give = append(give, member+";")
	}
	back := []string{"SET LOCAL statement_timeout = '10s';", p.guard(true),
		"REVOKE " + role + " FROM " + actor + ";",
		`REVOKE USAGE, CREATE ON SCHEMA "public" FROM ` + role + ";"}
	return accessScript(append(give, p.verifyRecipient())), accessScript(back)
}

// Recheck after the membership grant as well. A table lock serializes
// ownership, but an administrator can rename or replace an unrelated role.
func (p ownerPlan) verifyRecipient() string {
	return fmt.Sprintf(`DO $pgsage$
BEGIN
 IF NOT EXISTS(SELECT FROM pg_catalog.pg_auth_members m
 JOIN pg_catalog.pg_roles a ON m.member=a.oid
 JOIN pg_catalog.pg_roles o ON m.roleid=o.oid
 JOIN pg_catalog.pg_class c ON c.relowner=o.oid
 WHERE c.oid=%d AND o.rolname='%s' AND a.oid=%d AND a.rolname='%s'
 AND a.rolcanlogin AND NOT m.admin_option
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_auth_members WHERE roleid=a.oid)
 AND pg_catalog.pg_has_role(a.oid,o.oid,'USAGE')) THEN
  RAISE EXCEPTION 'Recipient changed. Request a fresh review.';
 END IF;
END
$pgsage$;`, p.t.TableOID, p.dedicated, p.actorOID, p.f.role)
}

// Pin names and OIDs again while holding the exact target lock. Any error
// aborts the transaction. CREATE ROLE has no reuse or collision fallback.
func (p ownerPlan) guard(takeBack bool) string {
	ownerCheck := fmt.Sprintf(`
 AND o.rolsuper AND o.oid=%d AND o.rolname=current_user
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_class
  WHERE relnamespace=n.oid AND relname='%s')`, p.adminOID, p.index)
	if takeBack {
		ownerCheck = fmt.Sprintf(`
 AND o.rolname='%s' AND NOT (o.rolsuper OR o.rolcanlogin OR o.rolcreaterole
  OR o.rolcreatedb OR o.rolbypassrls OR o.rolreplication)
 AND EXISTS(SELECT FROM pg_catalog.pg_auth_members
  WHERE roleid=o.oid AND member=a.oid AND NOT admin_option)`, p.dedicated)
	}
	return fmt.Sprintf(`DO $pgsage$
BEGIN
 PERFORM pg_catalog.set_config('search_path','pg_catalog',true);
 LOCK TABLE ONLY %s IN ACCESS EXCLUSIVE MODE;
 IF NOT EXISTS(SELECT 1`+ownerScopeSQL+`
 AND d.oid=%d AND d.datname='%s' AND n.oid=%d
 AND c.oid=%d AND c.relname='%s' AND a.oid=%d AND a.rolname='%s'
 AND current_user='%s' AND EXISTS(SELECT FROM pg_catalog.pg_roles
   WHERE oid=%d AND rolname=current_user AND rolsuper)
 AND pg_catalog.current_setting('server_version_num')::int/10000=%d%s
 ) THEN
  RAISE EXCEPTION 'Access scope changed. Request a fresh review.';
 END IF;
END
$pgsage$;`, pgx.Identifier{"public", p.f.table}.Sanitize(), p.t.DatabaseOID, p.database,
		p.schemaOID, p.t.TableOID, p.f.table, p.actorOID, p.f.role, p.f.owner, p.adminOID,
		p.f.version/10000, ownerCheck)
}
