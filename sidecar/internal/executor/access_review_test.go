package executor

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestAccessAdviceDoesNotGrantAdministrativeRoles(t *testing.T) {
	for _, owner := range []string{"postgres", "rds_superuser", "azure_pg_admin", "app_admin"} {
		f := accessFacts{role: "worker", schema: "Things", table: "Order", owner: owner, unsafeOwner: true}
		report := f.advice("drop_unused_index")
		if report == nil || report.Code != "missing_privilege" || report.Script != "" ||
			!strings.Contains(report.Fix, "owner") {
			t.Fatalf("unsafe owner %s: %+v", owner, report)
		}
	}
	f := accessFacts{role: "Alice\";DROP TABLE x;--", schema: "Foo", table: "Order", version: 170000}
	report := f.advice("analyze_table")
	if report == nil || !strings.Contains(report.Script,
		`GRANT MAINTAIN ON TABLE "Foo"."Order" TO "Alice"";DROP TABLE x;--";`) ||
		!strings.Contains(report.TakeBack, "REVOKE MAINTAIN") {
		t.Fatalf("expected an individually quoted table grant: %+v", report)
	}
	f.dbOwner = true
	f.usage = true
	if f.advice("analyze_table") != nil || f.advice("reindex_concurrently") == nil {
		t.Fatal("database ownership does not allow reindex")
	}
}

// A pooled read is retried on each view, without caching role grants.
// Concurrent execution remains serialized by existing leases.
func TestAccessUsesActingRoleAndRechecks(t *testing.T) {
	admin, ctx := requireDB(t)
	table := vpTable(t, ctx, admin, "vp_review_role")
	act, _ := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("review"))
	e := stuckExecutor(t, admin)
	e.WithPermission(permission.NewStore(admin, admin, "shop", ""))
	e.WithActionPool(act)
	report := e.ReviewAccess(ctx, "ANALYZE "+table)
	if report == nil || report.Code != "missing_privilege" {
		t.Fatalf("got %+v", report)
	}
	if vpServerVersion(t, ctx, admin) >= maintainMinVersion {
		if _, err := admin.Exec(ctx, report.Script); err != nil {
			t.Fatal(err)
		}
		if got := e.ReviewAccess(ctx, "ANALYZE "+table); got != nil {
			t.Fatalf("still blocked %+v", got)
		}
		if _, err := admin.Exec(ctx, report.TakeBack); err != nil {
			t.Fatal(err)
		}
		if got := e.ReviewAccess(ctx, "ANALYZE "+table); got == nil {
			t.Fatal("stale grant")
		}
	}
	for _, sql := range []string{"ANALYZE public.not_a_real_relation", "ANALYZE public.a,public.b"} {
		if got := e.ReviewAccess(ctx, sql); got == nil || got.Code != "access_unverified" {
			t.Fatalf("invalid target %s: %+v", sql, got)
		}
	}
}
