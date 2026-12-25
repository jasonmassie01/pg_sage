package analyzer

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/rolework"
	"time"
)

// WithRoleMemory binds live host telemetry before the analyzer loop starts.
func (a *Analyzer) WithRoleMemory(bytes func() int64, action *pgxpool.Pool) {
	a.roleMemory = bytes
	if action == nil {
		action = a.pool
	}
	a.roleAction = action
}

func (a *Analyzer) measuredRoleSpills(ctx context.Context) []Finding {
	p, ok, err := rolework.Read(ctx, a.catalog(), a.roleMemory(), a.cfg.Tuner.WorkMemMaxMB)
	if err != nil {
		a.evalFail("work_mem_promotion")
		a.logFn("WARN", "analyzer: daily role spill evidence unavailable: %v", err)
		return nil
	}
	if !ok {
		// Unknown memory, incomplete history and absent privileges cannot
		// prove that a previously observed workload recovered.
		a.eval.hold("work_mem_promotion")
		return nil
	}
	f := MeasuredRoleMemory(p)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var allowed bool
	err = a.roleAction.QueryRow(ctx, roleMemoryPrivilege, p.OID, p.Role, p.Database).Scan(&allowed)
	if err != nil {
		a.logFn("WARN", "analyzer: cannot establish role-setting privileges: %v", err)
	}
	if !allowed || err != nil {
		showRoleMemorySteps(&f)
	}
	return []Finding{f}
}

const roleMemoryPrivilege = `/* pg_sage role memory */ SELECT EXISTS (
    SELECT FROM pg_roles me, pg_roles target
    WHERE me.rolname=current_user AND target.oid=$1::bigint::oid
        AND target.rolname=$2 AND current_database()=$3
        AND target.oid<>me.oid AND NOT target.rolsuper AND target.rolcanlogin
        AND (me.rolsuper OR me.rolcreaterole AND (
            current_setting('server_version_num')::int<160000 OR EXISTS (
                SELECT FROM pg_auth_members m WHERE m.roleid=target.oid
                    AND m.member=me.oid AND m.admin_option))))`

func showRoleMemorySteps(f *Finding) {
	f.Detail["manual_sql"] = f.RecommendedSQL
	f.Detail["manual_undo"] = f.RollbackSQL
	f.RecommendedSQL = ""
	f.RollbackSQL = ""
	f.Recommendation += " Ask a database administrator to verify the role and apply these steps."
}

func MeasuredRoleMemory(p rolework.Proposal) Finding {
	return Finding{Category: "work_mem_promotion", Severity: "warning", ObjectType: "role",
		ObjectIdentifier: p.Role, Title: "Large queries in " + p.Database + " are writing temporary files",
		Detail: map[string]any{"role_name": p.Role, "role_oid": p.OID, "database": p.Database,
			"evidence_source": "daily_role_spills", "daily_calls": p.Calls,
			"daily_bytes": p.Bytes, "max_mb": p.MB, "current_kb": p.PriorKB,
			"max_connections": p.Connections, "spill_query_ids": p.Queries,
			DetailApprovalRequired: "Changing the default affects every new connection for this role."},
		Recommendation: fmt.Sprintf("%s wrote %.1f GiB in temporary files in the last day. "+
			"Allow up to %d MB per sort or hash in %s. A query can use more than one. "+
			"Programs that keep connections open see the change and its undo after reconnecting. "+
			"Compare temporary bytes per call after 24 hours.", p.Role, float64(p.Bytes)/(1<<30), p.MB, p.Database),
		RecommendedSQL: p.Statement(), RollbackSQL: p.Undo(), ActionRisk: "moderate"}
}
