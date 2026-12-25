package clone

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCleanupReservedUncertainReadAfterTimeout(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	r := seedReceipt(t, s, pool, "private-name", seeded{
		reaperScope, PurposeRehearsal, "private-ref", true, StatusDestroying})
	f := cleanupProvider("present")
	f.deleteErr = errors.Join(context.DeadlineExceeded, errors.New("private-token"))
	f.afterErr = errors.New("private-read")
	reaper := holderReaper(s, f, "another-holder")
	rep, err := reaper.Reap(ctx)
	failed := rep.Failed[r.ID]
	if err != nil || !errors.Is(failed, context.DeadlineExceeded) ||
		strings.Contains(failed.Error(), "private") || f.deletes != 1 || f.reads != 2 ||
		len(rep.Destroyed) != 0 || receiptByID(t, pool, r.ID).Status != StatusDestroying {
		t.Fatalf("ambiguous read: closed=%d calls=%d reads=%d err=%v",
			len(rep.Destroyed), f.deletes, f.reads, err)
	}
	f.stateErr = nil
	rep, err = reaper.Reap(ctx)
	if err != nil || len(rep.Destroyed) != 1 || f.deletes != 1 || f.reads != 3 {
		t.Fatalf("extra delete after recovery: %d %d %v", f.deletes, f.reads, err)
	}
}

func TestCleanupReservedOwnerVersusReaper(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	f := cleanupProvider("present")
	p := holderReceipting(t, f, s, holderConfig("old", ctx))
	c, err := p.Create(ctx, CloneSpec{})
	if err != nil {
		t.Fatal(err)
	}
	r := onlyReceipt(t, pool)
	ageHeartbeat(t, pool, r.ID, time.Hour)
	f.entered, f.release = make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- p.Destroy(ctx, c) }()
	select {
	case <-f.entered:
	case err := <-done:
		t.Fatalf("owner skipped its claim: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rep, err := holderReaper(s, f, "next").Reap(short)
	close(f.release)
	ownerErr := <-done
	if err != nil || ownerErr != nil || f.deletes != 1 || len(rep.Destroyed) != 0 ||
		len(rep.Failed) != 0 || receiptByID(t, pool, r.ID).Status != StatusDestroyed {
		t.Fatalf("owner and reaper overlapped: deletes=%d err=%v owner=%v",
			f.deletes, err, ownerErr)
	}
}

func TestCleanupReservedAnotherPurposeAndPendingName(t *testing.T) {
	for _, pending := range []bool{false, true} {
		s, pool, ctx := receiptStore(t)
		f := cleanupProvider("present")
		const old = "rehearsal-ab01cafe-0000-4000-8000-000000000001"
		const other = "rehearsal-ab01cafe-0000-4000-8000-000000000002"
		ref := ResourceName(Receipt{Name: old, Purpose: PurposeRehearsal})
		r := seedReceipt(t, s, pool, old, seeded{reaperScope, PurposeRehearsal, ref, true, ""})
		next := reaperScope
		next.DeploymentID = otherDeployment
		newer := seeded{next, PurposeDrill, ref, false, ""}
		if pending {
			newer.purpose, newer.ref = PurposeRehearsal, ""
		}
		owner := seedReceipt(t, s, pool, other, newer)
		rep, err := holderReaper(s, f, "copy").Reap(ctx)
		if err != nil || len(rep.Destroyed) != 0 || f.deletes != 0 || rep.FindFailed[r.ID] == nil ||
			receiptByID(t, pool, owner.ID).Status != owner.Status {
			t.Fatalf("unsafe reuse pending=%v: calls=%d err=%v", pending, f.deletes, err)
		}
	}
}

type renamedBranch struct {
	neonAPI
	name           string
	reads, deletes int
}

func (p *renamedBranch) GetBranch(_ context.Context, id string) (neonBranch, error) {
	p.reads++
	name := p.name
	if p.reads > 1 {
		name = "sage-rehearsal-11223344"
	}
	return neonBranch{ID: id, Name: name}, nil
}

func (p *renamedBranch) DeleteBranch(context.Context, string) error {
	p.deletes++
	return nil
}

func TestCleanupReservedNeonRenameBetweenReads(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	api := &renamedBranch{}
	adapter := &NeonBranchProvider{cfg: NeonConfig{
		ProjectID: "private-project", APIKey: "local-double", WaitTimeout: time.Second}, api: api}
	scope := ReceiptScope{DeploymentID: testDeployment,
		Adapter: NeonAdapter, Scope: adapter.TargetScope()}
	r := seedReceipt(t, s, pool, "private-name", seeded{
		scope, PurposeRehearsal, "br-owned-444", true, StatusDestroying})
	api.name = ResourceName(r)
	reaper := Reaper{Store: s, Provider: adapter, Scope: scope, Purpose: PurposeRehearsal}
	rep, err := reaper.Reap(ctx)
	if err != nil || api.reads < 2 || api.deletes != 0 || len(rep.Destroyed) != 0 ||
		len(rep.Failed)+len(rep.FindFailed) != 1 ||
		receiptByID(t, pool, r.ID).Status != StatusDestroying {
		t.Fatalf("rename after first read: reads=%d deletes=%d err=%v", api.reads, api.deletes, err)
	}
}

func TestCleanupReservedReadOnlyBoundsPrivacyAndScope(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	_, err := pool.Exec(ctx, `INSERT INTO sage.clone_instances
		(id,deployment_id,adapter,scope,ref,name,purpose,status,expires_at,updated_at)
		SELECT 9007199254740993+g,$1,'dle',$2,'private-ref-'||g,'private-name-'||g,
		'rehearsal','destroyed',now()-interval '3 hours',now()-interval '20 minutes'
		FROM generate_series(1,10) g`, testDeployment, reaperScope.Scope)
	if err != nil {
		t.Fatal(err)
	}
	f := cleanupProvider("present")
	reaper := holderReaper(s, f, "holder")
	report, err := reaper.VerifyCleanup(ctx)
	if err != nil || !report.Supported || !report.Limited || len(report.Checks) != 8 ||
		report.Checks[0].ReceiptID != 9007199254741003 || f.deletes != 0 || f.reads != 8 {
		t.Fatalf("lost bounded scope: report=%+v deletes=%d reads=%d err=%v",
			report, f.deletes, f.reads, err)
	}
	b, err := json.Marshal(report)
	if err != nil || strings.Contains(string(b), "private") ||
		!strings.Contains(string(b), `"receipt_id":"9007199254741003"`) {
		t.Fatalf("lossy or unsafe projection: %v", err)
	}
	reaper.Scope.DeploymentID = otherDeployment
	report, err = reaper.VerifyCleanup(ctx)
	if err != nil || !report.Supported || report.Limited || len(report.Checks) != 0 || f.reads != 8 {
		t.Fatalf("deployment scope leak: checks=%d reads=%d err=%v", len(report.Checks), f.reads, err)
	}
}

func TestCleanupReservedNoHistoryOrUnsupported(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	_, err := pool.Exec(ctx, `INSERT INTO sage.clone_instances
		(deployment_id,adapter,scope,ref,name,purpose,status,expires_at,updated_at)
		SELECT $1,'dle',$2,'ref'||g,'name'||g,'rehearsal','destroyed',
		now()-interval '3 hours',now()-g*interval '1 minute' FROM unnest(ARRAY[1,120]) g`,
		testDeployment, reaperScope.Scope)
	if err != nil {
		t.Fatal(err)
	}
	f := cleanupProvider("present")
	reaper := holderReaper(s, f, "owner")
	report, err := reaper.VerifyCleanup(ctx)
	if err != nil || !report.Supported || len(report.Checks) != 0 || f.reads != 0 {
		t.Fatalf("checked outside grace or expiry: %+v reads=%d err=%v", report, f.reads, err)
	}
	reaper.Provider = newHolderFake(KindBranch)
	report, err = reaper.VerifyCleanup(ctx)
	if err != nil || report.Supported || len(report.Checks) != 0 {
		t.Fatalf("provider without exact GET published a result: %+v %v", report, err)
	}
	reaper.Provider = f
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	report, err = reaper.VerifyCleanup(cancelled)
	if !errors.Is(err, context.Canceled) || !report.Limited || f.reads != 0 {
		t.Fatalf("ignored cancellation: %+v %v", report, err)
	}
}

type budgetProvider struct {
	*holderFake
	deadline time.Time
	deletes  int
}

func (p *budgetProvider) Destroy(ctx context.Context, c Clone) error {
	p.deletes++
	p.deadline, _ = ctx.Deadline()
	return p.holderFake.Destroy(ctx, c)
}

func TestCleanupAuditOwnerKeepsDeadline(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	api := &budgetProvider{holderFake: newHolderFake(KindThinClone)}
	p := holderReceipting(t, api, s, holderConfig("owner", ctx))
	c, err := p.Create(ctx, CloneSpec{})
	if err != nil {
		t.Fatal(err)
	}
	long, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	deadline, _ := long.Deadline()
	if err := p.Destroy(long, c); err != nil || !api.deadline.Equal(deadline) || api.deletes != 1 {
		t.Fatalf("owner timeout changed: calls=%d remaining=%v err=%v",
			api.deletes, time.Until(api.deadline), err)
	}
	r := seedReceipt(t, s, pool, "another", seeded{
		reaperScope, PurposeRehearsal, "ref-another", true, ""})
	rep, err := holderReaper(s, api, "next").Reap(long)
	if err != nil || api.deletes != 2 || len(rep.Destroyed) != 1 || rep.Destroyed[0].ID != r.ID ||
		api.deadline.IsZero() || time.Until(api.deadline) > cleanupTimeout {
		t.Fatalf("reaper timeout changed: calls=%d remaining=%v err=%v",
			api.deletes, time.Until(api.deadline), err)
	}
}

func TestCleanupAuditStaleOwnerChanged(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	api := cleanupProvider("present")
	p := holderReceipting(t, api, s, holderConfig("holder-before", ctx))
	c, err := p.Create(ctx, CloneSpec{})
	if err != nil {
		t.Fatal(err)
	}
	r := onlyReceipt(t, pool)
	_, err = pool.Exec(ctx, `UPDATE sage.clone_instances SET holder_id='new-holder'
		WHERE id=$1`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Destroy(ctx, c)
	if !errors.Is(err, ErrReceiptState) || api.deletes != 0 || api.reads != 0 ||
		receiptByID(t, pool, r.ID).Status != StatusReady {
		t.Fatalf("stale live map applied after owner changed: %d %d %v",
			api.deletes, api.reads, err)
	}
}

func TestCleanupAuditScopeBeforeClaim(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	api := &renamedBranch{}
	p := &NeonBranchProvider{cfg: NeonConfig{ProjectID: "wrong", APIKey: "local-double"}, api: api}
	scope := ReceiptScope{DeploymentID: testDeployment, Adapter: NeonAdapter, Scope: "projects/right"}
	r := seedReceipt(t, s, pool, "scope-test", seeded{
		scope, PurposeRehearsal, "br-test-385", true, ""})
	reaper := Reaper{Store: s, Provider: p, Scope: scope, Purpose: PurposeRehearsal}
	rep, err := reaper.Reap(ctx)
	if err != nil || rep.FindFailed[r.ID] == nil || api.reads+api.deletes != 0 ||
		receiptByID(t, pool, r.ID).Status != StatusReady {
		t.Fatalf("mismatched provider scope claimed a receipt: %d %d %v",
			api.reads, api.deletes, err)
	}
}

func TestCleanupAuditUnavailableIsNotAnOrphan(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	r := seedReceipt(t, s, pool, "private", seeded{
		reaperScope, PurposeRehearsal, "private-ref", true, StatusDestroyed})
	_, err := pool.Exec(ctx, `UPDATE sage.clone_instances SET updated_at=now()-interval '30 minutes'
		WHERE id=$1`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	f := cleanupProvider("present")
	f.stateErr = errors.New("private-response")
	reaper := holderReaper(s, f, "next")
	rep, err := reaper.Reap(ctx)
	if err != nil || len(rep.FindFailed) != 0 || len(rep.Cleanup.Checks) != 1 ||
		!rep.Cleanup.Limited || rep.Cleanup.Checks[0].State != "unavailable" || f.deletes != 0 {
		t.Fatalf("unavailable lookup became a claim: report=%+v err=%v", rep.Cleanup, err)
	}
	f.stateErr = nil
	rep, err = reaper.Reap(ctx)
	if err != nil || !errors.Is(rep.FindFailed[r.ID], ErrCloneLeftBehind) || f.deletes != 0 {
		t.Fatalf("a prior read error suppressed the real orphan: %v %d", err, f.deletes)
	}
}

func TestCleanupFreshDeploymentIdentityAndClaimVersion(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	f := cleanupProvider("present")
	p := holderReceipting(t, f, s, holderConfig("owner", ctx))
	c, err := p.Create(ctx, CloneSpec{})
	if err != nil {
		t.Fatal(err)
	}
	r := onlyReceipt(t, pool)
	_, err = pool.Exec(ctx, `UPDATE sage.clone_instances SET deployment_id=$2 WHERE id=$1`,
		r.ID, otherDeployment)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Destroy(ctx, c); !errors.Is(err, ErrReceiptState) || f.deletes+f.reads != 0 {
		t.Fatalf("owner followed changed deployment: %d %d %v", f.deletes, f.reads, err)
	}
	old, err := s.MarkDestroying(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `UPDATE sage.clone_instances SET updated_at=updated_at+interval '1 second'
		WHERE id=$1`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.finishCleanup(ctx, f, old, c, reaperClaim)
	if !errors.Is(err, errClaimLost) || f.deletes+f.reads != 0 ||
		receiptByID(t, pool, r.ID).Status != StatusDestroying {
		t.Fatalf("stale claim sent a request: %d %d %v", f.deletes, f.reads, err)
	}
}

func TestCleanupFreshInvalidReadOnlyRequests(t *testing.T) {
	f := cleanupProvider("present")
	r := holderReaper(nil, f, "observer")
	if report, err := r.VerifyCleanup(t.Context()); !errors.Is(err, ErrNoReceiptStore) ||
		!report.Limited || len(report.Checks) > 0 || f.reads != 0 {
		t.Fatalf("missing store produced evidence: %+v %v", report, err)
	}
	r.Scope.DeploymentID = "wrong"
	if report, err := r.VerifyCleanup(t.Context()); !errors.Is(err, ErrInvalidReceipt) ||
		len(report.Checks) > 0 || f.reads != 0 {
		t.Fatalf("bad scope produced evidence: %+v %v", report, err)
	}
	r.Scope = reaperScope
	r.Provider = nil
	if report, err := r.VerifyCleanup(t.Context()); err == nil || report.Supported || f.reads != 0 {
		t.Fatalf("nil provider treated as supported: %+v %v", report, err)
	}
}

func TestCleanupClosedAndPendingNameCollision(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	const stale = "rehearsal-abcdefab-0000-4000-8000-000000000001"
	const pending = "rehearsal-abcdefab-0000-4000-8000-000000000002"
	r := seedReceipt(t, s, pool, stale, seeded{
		reaperScope, PurposeRehearsal, "sage-rehearsal-abcdefab", true, StatusDestroyed})
	_, err := pool.Exec(ctx, `UPDATE sage.clone_instances SET updated_at=now()-interval '20 minutes'
		WHERE id=$1`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	live := seedReceipt(t, s, pool, pending, seeded{reaperScope, PurposeRehearsal, "", false, ""})
	f := cleanupProvider("present")
	rep, err := holderReaper(s, f, "owner").Reap(ctx)
	if err != nil || len(rep.FindFailed) != 0 || f.deletes+f.reads != 0 ||
		len(rep.Cleanup.Checks) != 1 || rep.Cleanup.Checks[0].State != "identity_mismatch" ||
		receiptByID(t, pool, live.ID).Status != StatusCreating {
		t.Fatalf("a pending replacement became a confirmed orphan: %+v %v",
			rep.Cleanup, err)
	}
}

func TestCleanupFreshPendingNameScopeAndLimit(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	const old = "rehearsal-abcdef01-0000-4000-8000-000000000001"
	const other = "rehearsal-abcdef01-0000-4000-8000-000000000002"
	r := seedReceipt(t, s, pool, old, seeded{
		reaperScope, PurposeRehearsal, "sage-rehearsal-abcdef01", true, StatusDestroyed})
	_, err := pool.Exec(ctx, `UPDATE sage.clone_instances SET updated_at=now()-interval '22 minutes'
		WHERE id=$1`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	scope := reaperScope
	scope.Scope = "another-adapter-endpoint"
	seedReceipt(t, s, pool, other, seeded{scope, PurposeRehearsal, "", false, ""})
	f := cleanupProvider("present")
	reaper := holderReaper(s, f, "owner")
	rep, err := reaper.Reap(ctx)
	if err != nil || !errors.Is(rep.FindFailed[r.ID], ErrCloneLeftBehind) ||
		f.deletes != 0 || f.reads != 1 {
		t.Fatalf("unrelated scope hid an orphan: %+v %v", rep.Cleanup, err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO sage.clone_instances
		(deployment_id,adapter,scope,name,purpose,status,expires_at)
		SELECT $1,'dle',$2,'another-'||g,'rehearsal','creating',now()+interval '1 hour'
		FROM generate_series(1,101) g`, testDeployment, reaperScope.Scope)
	if err != nil {
		t.Fatal(err)
	}
	rep, err = reaper.Reap(ctx)
	if err != nil || !rep.Cleanup.Limited || len(rep.FindFailed) != 0 || f.reads != 1 ||
		len(rep.Cleanup.Checks) != 1 || rep.Cleanup.Checks[0].State != "unavailable" ||
		f.deletes != 0 {
		t.Fatalf("pending-name overflow implied ownership: %+v %v", rep.Cleanup, err)
	}
}
