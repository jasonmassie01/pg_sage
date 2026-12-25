package changeplan

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// Two different halts of independent steps have identical approval content.
// A resume may skip only the failure the operator actually reviewed.
func TestReviewedPlanSecondHalt(t *testing.T) {
	f := newEngineFixture(t, "reviewed_second_halt")
	first := failFirst(t, f, independent(2, 101))
	ctx := WithReviewedPlan(f.ctx, first.PlanHash, first.UpdatedAt)
	if err := f.store.Resume(ctx, first.ID, first.PlanHash, 9); err != nil {
		t.Fatalf("resume first halt: %v", err)
	}
	f.manual.mu.Lock()
	f.manual.refuse[first.Steps[1].ProposedSQL] = "second refusal"
	f.manual.mu.Unlock()
	second := f.runUntil(first.ID, "improved", 8)
	if second.Status != StatusHalted || second.Steps[1].Runtime.State != StateFailed ||
		second.PlanHash != first.PlanHash || second.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("second halt: %s %s %s at %v", second.Status, second.Steps[1].Runtime.State,
			second.PlanHash, second.UpdatedAt)
	}
	events := f.events(first.ID)
	if err := f.store.Resume(ctx, first.ID, first.PlanHash, 9); !errors.Is(err, ErrStaleHash) {
		t.Fatalf("repeat old resume: %v, want ErrStaleHash", err)
	}
	fresh := WithReviewedPlan(f.ctx, second.PlanHash, second.UpdatedAt)
	err := f.store.Resume(fresh, second.ID, threeStepHashOther(), 9)
	if !errors.Is(err, ErrStaleHash) {
		t.Fatalf("fresh review with stale body: %v, want ErrStaleHash", err)
	}
	if !reflect.DeepEqual(second, f.get(first.ID)) || !reflect.DeepEqual(events, f.events(first.ID)) {
		t.Fatal("stale resume changed the halted plan or its events")
	}
	if err := f.store.Resume(fresh, second.ID, second.PlanHash, 9); err != nil {
		t.Fatalf("resume second halt: %v", err)
	}
	got := f.get(first.ID)
	if got.Status != StatusRunning || got.Steps[1].Runtime.State != StateSkipped ||
		got.Steps[1].Runtime.ResumedAt == nil || len(f.events(first.ID)) != len(events)+1 {
		t.Fatal("fresh resume did not skip the second failure and record one event")
	}
}

func TestReviewedPlanOnlyStoredHashMatches(t *testing.T) {
	f := newEngineFixture(t, "reviewed_rows")
	p := mustCreate(t, f.store, threeStepPlan())
	ctx := WithReviewedPlan(f.ctx, p.PlanHash, p.UpdatedAt)
	cmd, err := f.pool.Exec(f.ctx, `UPDATE sage.plan SET goal = 'changed outside the store'
		WHERE id = $1`, p.ID)
	if err != nil || cmd.RowsAffected() != 1 {
		t.Fatalf("edit persisted content: %v", err)
	}
	edited := f.get(p.ID)
	if edited.PlanHash != p.PlanHash || PlanHash(edited) == p.PlanHash {
		t.Fatal("fixture did not distinguish stored and calculated hashes")
	}
	if err := f.store.Reject(ctx, p.ID, "wrong rollout", 9); !errors.Is(err, ErrStaleHash) {
		t.Fatalf("reject different stored content: %v, want ErrStaleHash", err)
	}
	if got := f.get(p.ID); !reflect.DeepEqual(edited, got) {
		t.Fatal("stale rejection changed plan")
	}
}

func TestReviewedPlanRefusesMissingRevision(t *testing.T) {
	f := newEngineFixture(t, "reviewed_missing")
	p := f.approved(independent(2, 101))
	for _, at := range []time.Time{{}, p.UpdatedAt.Add(time.Nanosecond)} {
		ctx := WithReviewedPlan(f.ctx, p.PlanHash, at)
		if err := f.store.Cancel(ctx, p.ID, "", 9); !errors.Is(err, ErrStaleHash) {
			t.Fatalf("cancel with timestamp %v: %v, want ErrStaleHash", at, err)
		}
	}
	if got := f.get(p.ID); got.Status != StatusApproved {
		t.Fatalf("unexpected cancellation: %s", got.Status)
	}
}

func TestReviewedPlanIdempotentPrefix(t *testing.T) {
	f := newEngineFixture(t, "review_prefix")
	p := mustCreate(t, f.store, independent(3, 101))
	d := Decision{PlanHash: p.PlanHash, Mode: ModeUpTo, UpTo: 1, Via: ViaAPI}
	first, err := f.store.ApproveWith(f.ctx, p.ID, d, 8)
	if err != nil || first.ID <= 0 {
		t.Fatalf("first prefix: %v", err)
	}
	approved, events := f.get(p.ID), f.events(p.ID)
	old := WithReviewedPlan(f.ctx, approved.PlanHash, approved.UpdatedAt)
	same, err := f.store.ApproveWith(f.ctx, p.ID, d, 9)
	if err != nil || first.ID != same.ID || !reflect.DeepEqual(approved, f.get(p.ID)) ||
		!reflect.DeepEqual(events, f.events(p.ID)) {
		t.Fatalf("idempotent prefix moved revision or produced a second decision: %v", err)
	}
	d.UpTo = 2
	next, err := f.store.ApproveWith(f.ctx, p.ID, d, 9)
	if err != nil || next.ID == same.ID || next.UpTo == nil || *next.UpTo != 2 {
		t.Fatalf("replacement prefix: %+v, %v", next, err)
	}
	if err := f.store.Cancel(old, p.ID, "", 8); !errors.Is(err, ErrStaleHash) {
		t.Fatalf("cancel using prior prefix: %v", err)
	}
	current := f.get(p.ID)
	if current.Status != StatusApproved || current.PlanHash != approved.PlanHash ||
		!current.UpdatedAt.After(approved.UpdatedAt) || len(f.events(p.ID)) != len(events)+1 {
		t.Fatal("replacement prefix did not retain its new approval and distinct revision")
	}
}

// A transaction may start before its predecessor and wait for the lock.
// Simulate a writer with a later timestamp and require forward progress.
func TestReviewedPlanGrantAfterLaterClock(t *testing.T) {
	f := newEngineFixture(t, "review_clock")
	p := mustCreate(t, f.store, independent(2, 101))
	var at time.Time
	err := f.pool.QueryRow(f.ctx, `UPDATE sage.plan SET updated_at = now() + interval '1 hour'
		WHERE id = $1 RETURNING updated_at`, p.ID).Scan(&at)
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.store.ApproveStep(f.ctx, p.ID, p.Steps[0].ID, p.PlanHash, 7, ViaAPI)
	after := f.get(p.ID)
	if err != nil || a.ID <= 0 || after.Status != StatusProposed ||
		!after.UpdatedAt.Equal(at.Add(time.Microsecond)) || after.PlanHash != p.PlanHash {
		t.Fatalf("grant must advance the stored instant without changing status or hash: %v", err)
	}
	if _, err := f.store.Approve(f.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	if got := f.get(p.ID); got.Status != StatusApproved || !got.UpdatedAt.After(after.UpdatedAt) {
		t.Fatal("approval moved revision backwards")
	}
}

// Releasing the next stage and invalidating the old cancellation are one
// decision even when two people grant the same stage concurrently.
func TestReviewedPlanRunningGrant(t *testing.T) {
	f := newEngineFixture(t, "review_running_grant")
	p := f.approvedAs(chain(3, 101), ModeUpTo, 1)
	held := f.settle(p.ID, 10)
	if held.Status != StatusRunning || held.Steps[1].Runtime.State != StateAwaitingApproval ||
		f.manual.callCount() != 1 {
		t.Fatal("expected only the approved prefix to run")
	}
	events := f.events(p.ID)
	type result struct {
		a   StepApproval
		err error
	}
	out := make(chan result, 2)
	for _, user := range []int{7, 8} {
		go func() {
			a, err := f.store.ApproveStep(f.ctx, p.ID, held.Steps[1].ID, held.PlanHash, user, ViaAPI)
			out <- result{a, err}
		}()
	}
	one, two := <-out, <-out
	if one.err != nil || two.err != nil || one.a.ID <= 0 || one.a.ID != two.a.ID ||
		len(f.events(p.ID)) != len(events)+1 {
		t.Fatalf("competing grants: %+v %+v", one, two)
	}
	seen := WithReviewedPlan(f.ctx, held.PlanHash, held.UpdatedAt)
	if err := f.store.Cancel(seen, p.ID, "", 9); !errors.Is(err, ErrStaleHash) {
		t.Fatalf("old cancellation after a new grant: %v", err)
	}
	now := f.get(p.ID)
	if !now.UpdatedAt.After(held.UpdatedAt) || now.Status != StatusRunning ||
		now.Steps[1].Runtime.State != StatePending {
		t.Fatal("new approval must release stage 2 and change the reviewed revision together")
	}
	after := f.settle(p.ID, 10)
	if after.Steps[1].Runtime.State != StateKept ||
		after.Steps[2].Runtime.State != StateAwaitingApproval || f.manual.callCount() != 2 {
		t.Fatal("grant did not remain limited to stage 2")
	}
}
