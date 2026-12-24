package envbind

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/clone"
)

type guidanceFixture struct {
	ctx     context.Context
	control *pgxpool.Pool
	member  Database
	binder  *Binder
}

func guidanceSetup(t *testing.T) guidanceFixture {
	t.Helper()
	control, ctx := controlPool(t)
	app := extraPool(t, ctx, "guidance")
	id := newID(t, control, app)
	db := Database{ID: id, Name: "sandbox-" + id[:8], Pool: app, ProviderRef: "dle:private-a"}
	b := NewBinder(control, clone.NewReceiptStore(control), WithPendingTTL(time.Minute))
	return guidanceFixture{ctx: ctx, control: control, member: db, binder: b}
}

func (g guidanceFixture) exec(t *testing.T, sql string, key any) {
	t.Helper()
	tag, err := g.control.Exec(g.ctx, sql, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expected exactly one control change %v, %v", tag, err)
	}
}

func (g guidanceFixture) branch(t *testing.T) int64 {
	t.Helper()
	receipts := clone.NewReceiptStore(g.control)
	r, err := receipts.Record(g.ctx, clone.Receipt{
		DeploymentID: "00000000-0000-4000-8000-00000000d002",
		Adapter:      "dle", Scope: "test", Name: g.member.Name,
		Purpose: clone.PurposeSandbox, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		g.exec(t, "DELETE FROM sage.clone_instances WHERE id=$1", r.ID)
	})
	if _, err := receipts.MarkReady(g.ctx, r.ID, "private-a"); err != nil {
		t.Fatal(err)
	}
	labelDev(t, g.ctx, g.binder, g.member, EnvBranch)
	return r.ID
}

func (g guidanceFixture) reconcile(t *testing.T, critical bool) {
	t.Helper()
	report, err := g.binder.Reconcile(g.ctx, []Database{g.member}, Fence{})
	if err != nil || len(report.Failed) != 0 || report.Observed != 1 ||
		slices.Contains(report.Critical, g.member.Name) != critical {
		t.Errorf("critical=%t, observed=%d, failures=%d, err=%v", critical,
			report.Observed, len(report.Failed), err)
	}
}

func (g guidanceFixture) checkFinding(t *testing.T, cause, code string) {
	t.Helper()
	var title, detail, rec, recommended, rollback string
	var count int
	err := g.member.Pool.QueryRow(g.ctx, `SELECT title,detail::text,recommendation,
		recommended_sql,rollback_sql,occurrence_count FROM sage.findings
		WHERE category=$1 AND object_identifier=$2 AND status='open' AND severity='critical'`,
		FindingCategory, g.member.ID).Scan(&title, &detail, &rec, &recommended, &rollback, &count)
	if err != nil || count != 1 || recommended != "" || rollback != "" ||
		!strings.Contains(detail, code) || !strings.Contains(strings.ToLower(title), cause) ||
		!strings.Contains(strings.ToLower(rec), "owner") {
		t.Errorf("expected one %q finding with safe owner action, count=%d err=%v", code, count, err)
	}
	safeNotice(t, title+" "+detail+" "+rec)
}

func (g guidanceFixture) checkClosed(t *testing.T) {
	t.Helper()
	var total, resolved int
	err := g.member.Pool.QueryRow(g.ctx, `SELECT count(*),count(*) FILTER
		(WHERE status='resolved' AND resolved_at IS NOT NULL) FROM sage.findings
		WHERE category=$1 AND object_identifier=$2`, FindingCategory, g.member.ID).
		Scan(&total, &resolved)
	if err != nil || total != 1 || resolved != 1 {
		t.Fatalf("one recovery expected, total %d resolved %d err %v", total, resolved, err)
	}
}

func TestGuidanceExpiredReceiptConcurrentRecovery(t *testing.T) {
	g := guidanceSetup(t)
	id := g.branch(t)
	g.exec(t, "UPDATE sage.clone_instances SET expires_at=now()-interval '1 minute' WHERE id=$1", id)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { g.reconcile(t, true) })
	}
	wg.Wait()
	g.checkFinding(t, "no active", ReasonReceiptMissing)
	if n := findingCount(t, g.ctx, g.member.Pool, g.member.ID); n != 1 {
		t.Fatalf("expected one open finding, got %d", n)
	}
	offline := g.member
	offline.Pool = nil
	rep, err := g.binder.Reconcile(g.ctx, []Database{offline}, Fence{})
	if err != nil || rep.Failed[offline.Name] == nil || rep.Observed != 0 {
		t.Fatal("missing observation was counted as evidence")
	}
	g.checkFinding(t, "no active", ReasonReceiptMissing)
	g.exec(t, "UPDATE sage.clone_instances SET expires_at=now()+interval '1 hour' WHERE id=$1", id)
	b, err := g.binder.EnvironmentOf(g.ctx, g.member)
	if err != nil || b.Env != EnvBranch || !b.Evidence.Verified || b.Evidence.Critical {
		t.Fatalf("branch proof did not recover, env=%s err=%v", b.Env, err)
	}
	g.reconcile(t, false)
	g.reconcile(t, false)
	g.checkClosed(t)
}

func TestGuidanceUnverifiedDoesNotClose(t *testing.T) {
	g := guidanceSetup(t)
	labelDev(t, g.ctx, g.binder, g.member, EnvDev)
	g.member.ProviderRef = "dle:private-b"
	g.reconcile(t, true)
	g.checkFinding(t, "identity changed", ReasonBindingChanged)
	g.member.ProviderRef = "dle:private-a"
	g.exec(t, "UPDATE sage.guard_environment_labels SET verified=false WHERE database_id=$1",
		g.member.ID)
	g.reconcile(t, false)
	if n := findingCount(t, g.ctx, g.member.Pool, g.member.ID); n != 1 {
		t.Fatal("the issue was closed on an unverified observation")
	}
	labelDev(t, g.ctx, g.binder, g.member, EnvDev)
	g.reconcile(t, false)
	g.checkClosed(t)
}

func TestGuidancePendingExpiry(t *testing.T) {
	g := guidanceSetup(t)
	result, err := g.binder.SetLabel(g.ctx, g.member, EnvDev, "private-admin")
	if err != nil || !result.Pending || result.Applied {
		t.Fatalf("first request must remain pending, err=%v", err)
	}
	for _, reason := range []string{"approval_pending", "approval_expired"} {
		if reason == "approval_expired" {
			g.exec(t, `UPDATE sage.guard_environment_labels SET pending_at=now()-interval '2 minutes'
				WHERE database_id=$1`, g.member.ID)
		}
		b, err := g.binder.EnvironmentOf(g.ctx, g.member)
		if err != nil || b.Env != EnvProd || b.Evidence.Verified || b.Evidence.Critical ||
			!slices.Contains(b.Evidence.Reasons, reason) {
			t.Errorf("missing %s evidence under production rules, got %v", reason, b.Evidence.Reasons)
		}
	}
	labelDev(t, g.ctx, g.binder, g.member, EnvDev)
	b, err := g.binder.EnvironmentOf(g.ctx, g.member)
	if err != nil || b.Env != EnvDev || !slices.Equal(b.Evidence.Reasons, []string{ReasonVerified}) {
		t.Fatalf("stale approval message after fresh two-person decision %v", b.Evidence.Reasons)
	}
}
