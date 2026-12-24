package clone

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// A provider can accept the deletion without removing the clone. The
// receipt store is real PostgreSQL. In particular the concurrency tests
// use different sessions and never depend on a fixed sleep.
type cleanupFake struct {
	*holderFake
	mu             sync.Mutex
	state          string
	stateErr       error
	after          string
	afterErr       error
	deleteErr      error
	entered        chan struct{}
	release        chan struct{}
	reads, deletes int
	deadline       bool
}

func cleanupProvider(state string) *cleanupFake {
	return &cleanupFake{holderFake: newHolderFake(KindBranch), state: state, after: "absent"}
}

func (f *cleanupFake) cleanupState(ctx context.Context, name, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if name == "" || ref == "" {
		return "", errors.New("missing provider identity")
	}
	_, f.deadline = ctx.Deadline()
	return f.state, f.stateErr
}

func (f *cleanupFake) Destroy(ctx context.Context, c Clone) error {
	f.mu.Lock()
	f.deletes++
	first := f.deletes == 1
	f.mu.Unlock()
	if first && f.entered != nil {
		close(f.entered)
		select {
		case <-f.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.stateErr = f.after, f.afterErr
	return f.deleteErr
}

func TestCleanupConcurrentReapersClaimOnce(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	r := seedReceipt(t, s, pool, "private-name", seeded{
		reaperScope, PurposeRehearsal, "private-ref", true, ""})
	f := cleanupProvider("present")
	f.entered, f.release = make(chan struct{}), make(chan struct{})
	reaper := holderReaper(s, f, "next-holder")
	done := make(chan error, 1)
	go func() {
		report, err := reaper.Reap(ctx)
		if err == nil && (len(report.Destroyed) != 1 || report.Destroyed[0].ID != r.ID) {
			err = errors.New("first reaper did not finish its claim")
		}
		done <- err
	}()
	select {
	case <-f.entered:
	case err := <-done:
		t.Fatalf("first claim never started: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rep, err := reaper.Reap(short)
	close(f.release)
	first := <-done
	if err != nil || first != nil || len(rep.Destroyed) != 0 || len(rep.Failed) != 0 ||
		f.deletes != 1 || receiptByID(t, pool, r.ID).Status != StatusDestroyed {
		t.Fatalf("concurrent teardown: calls=%d second=%d failures=%d err=%v first=%v",
			f.deletes, len(rep.Destroyed), len(rep.Failed), err, first)
	}
}

func TestCleanupRefAlreadyHasALiveOwner(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	old := seedReceipt(t, s, pool, "stale", seeded{
		reaperScope, PurposeRehearsal, "private-ref", true, StatusDestroying})
	current := seedReceipt(t, s, pool, "current", seeded{
		reaperScope, PurposeRehearsal, "private-ref", false, ""})
	f := cleanupProvider("present")
	report, err := holderReaper(s, f, "holder").Reap(ctx)
	if err != nil || len(report.Destroyed) > 0 || f.deletes != 0 ||
		report.FindFailed[old.ID] == nil ||
		strings.Contains(report.FindFailed[old.ID].Error(), "private") ||
		receiptByID(t, pool, current.ID).Status != StatusReady ||
		receiptByID(t, pool, old.ID).Status != StatusDestroying {
		t.Fatalf("replacement deletion risk: calls=%d warnings=%d err=%v",
			f.deletes, len(report.FindFailed), err)
	}
}

func TestCleanupHandlesTimeoutAfterDelete(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	r := seedReceipt(t, s, pool, "private-name", seeded{
		reaperScope, PurposeRehearsal, "private-ref", true, ""})
	f := cleanupProvider("present")
	f.deleteErr = context.DeadlineExceeded
	reaper := holderReaper(s, f, "next")
	rep, err := reaper.Reap(ctx)
	if err != nil || len(rep.Destroyed) != 1 || rep.Destroyed[0].ID != r.ID ||
		f.deletes != 1 || f.reads < 2 || len(rep.Failed) != 0 || !f.deadline ||
		receiptByID(t, pool, r.ID).Status != StatusDestroyed {
		t.Fatalf("timeout after actual deletion: calls=%d reads=%d confirmed=%d err=%v",
			f.deletes, f.reads, len(rep.Destroyed), err)
	}
	again, err := reaper.Reap(ctx)
	if err != nil || len(again.Destroyed) != 0 || f.deletes != 1 {
		t.Fatalf("retried confirmed deletion: %d %v", f.deletes, err)
	}
}

func TestCleanupAmbiguousProviderNeverDeletes(t *testing.T) {
	for _, state := range []string{"conflict", "unknown", "", "unrecognized", "read-error"} {
		t.Run(state, func(t *testing.T) {
			s, pool, ctx := receiptStore(t)
			r := seedReceipt(t, s, pool, "private-name", seeded{
				reaperScope, PurposeRehearsal, "private-ref", true, StatusDestroying})
			f := cleanupProvider(state)
			if state == "read-error" {
				f.stateErr = errors.New("private-secret")
			}
			rep, err := holderReaper(s, f, "owner").Reap(ctx)
			warn := rep.FindFailed[r.ID]
			if err != nil || warn == nil || f.deletes != 0 || !f.deadline ||
				strings.Contains(warn.Error(), "private") ||
				receiptByID(t, pool, r.ID).Status != StatusDestroying {
				t.Fatalf("unverified target: calls=%d reads=%d warning=%t err=%v",
					f.deletes, f.reads, warn != nil, err)
			}
		})
	}
}

func TestCleanupAlreadyAbsentClosesWithoutDelete(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	r := seedReceipt(t, s, pool, "private-name", seeded{
		reaperScope, PurposeRehearsal, "private-ref", true, StatusDestroying})
	f := cleanupProvider("absent")
	rep, err := holderReaper(s, f, "owner").Reap(ctx)
	if err != nil || len(rep.Destroyed) != 1 || rep.Destroyed[0].ID != r.ID ||
		f.reads != 1 || f.deletes != 0 || receiptByID(t, pool, r.ID).Status != StatusDestroyed {
		t.Fatalf("absent target: read=%d deleted=%d closed=%d err=%v",
			f.reads, f.deletes, len(rep.Destroyed), err)
	}
}

func TestCleanupDetectsClosedOrphanWithoutMutatingIt(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	r := seedReceipt(t, s, pool, "private-name", seeded{
		reaperScope, PurposeRehearsal, "private-ref", true, StatusDestroyed})
	_, err := pool.Exec(ctx, `UPDATE sage.clone_instances SET updated_at=now()-interval '20 minutes',
		expires_at=now()-interval '30 minutes' WHERE id=$1`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := receiptByID(t, pool, r.ID)
	f := cleanupProvider("present")
	reaper := holderReaper(s, f, "next")
	for i := range 2 {
		rep, err := reaper.Reap(ctx)
		check := rep.FindFailed[r.ID]
		if err != nil || len(rep.FindFailed) != 1 || !errors.Is(check, ErrCloneLeftBehind) ||
			f.reads != i+1 || !f.deadline || f.deletes != 0 || len(rep.Destroyed) != 0 ||
			strings.Contains(check.Error(), "private") || len(rep.Failed) != 0 {
			t.Fatalf("closed orphan: reads=%d deletes=%d warned=%t err=%v",
				f.reads, f.deletes, check != nil, err)
		}
	}
	f.state = "absent"
	rep, err := reaper.Reap(ctx)
	now := receiptByID(t, pool, r.ID)
	if err != nil || len(rep.FindFailed) > 0 || f.deletes != 0 || f.reads != 3 ||
		!before.UpdatedAt.Equal(now.UpdatedAt) || now.Status != StatusDestroyed {
		t.Fatalf("read-only reconciliation changed a receipt: calls=%d reads=%d err=%v",
			f.deletes, f.reads, err)
	}
}

func TestCleanupStaleOwnerDoesNotDestroyAfterReaper(t *testing.T) {
	s, pool, ctx := receiptStore(t)
	f := cleanupProvider("present")
	cfg := holderConfig("old-holder", ctx)
	p := holderReceipting(t, f, s, cfg)
	c, err := p.Create(ctx, CloneSpec{})
	if err != nil {
		t.Fatal(err)
	}
	r := onlyReceipt(t, pool)
	ageHeartbeat(t, pool, r.ID, time.Hour)
	rep, err := holderReaper(s, f, "new-holder").Reap(ctx)
	if err != nil || len(rep.Destroyed) != 1 || f.deletes != 1 {
		t.Fatalf("missed expired clone: %d %v", f.deletes, err)
	}
	f.state = "present"
	err = p.Destroy(ctx, c)
	if !errors.Is(err, ErrReceiptState) || f.deletes != 1 {
		t.Fatalf("stale owner's delete: %d %v", f.deletes, err)
	}
}

// A create request and the provider resource do not become visible
// atomically. Run the actual competing reaper in the reply gap.
type slowCreate struct {
	*cleanupFake
	visible     bool
	beforeReply func()
}

func (p *slowCreate) Create(ctx context.Context, spec CloneSpec) (Clone, error) {
	if !p.visible {
		p.beforeReply()
	}
	c, err := p.cleanupFake.Create(ctx, spec)
	if p.visible {
		p.beforeReply()
	}
	return c, err
}

func TestCleanupLateCreateReply(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		visible, cancelled, reassigned bool
		wantDeletes                    int
	}{
		{"already_destroyed", true, false, false, 1},
		{"already_destroyed_cancelled", true, true, false, 1},
		{"actually_late", false, false, false, 1},
		{"reference_reassigned", false, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, pool, ctx := receiptStore(t)
			caller, cancel := context.WithCancel(ctx)
			defer cancel()
			f := &slowCreate{cleanupFake: cleanupProvider("present"), visible: tc.visible}
			p := holderReceipting(t, f, s, holderConfig("maker", ctx))
			f.beforeReply = func() {
				r := onlyReceipt(t, pool)
				_, err := pool.Exec(ctx, `UPDATE sage.clone_instances
					SET expires_at=now()-interval '1 minute' WHERE id=$1`, r.ID)
				if err != nil {
					t.Fatal(err)
				}
				rep, err := holderReaper(s, f, "other").Reap(ctx)
				got := receiptByID(t, pool, r.ID).Status
				if err != nil || tc.visible && (len(rep.Destroyed) != 1 || got != StatusDestroyed) ||
					!tc.visible && got != StatusFailed {
					t.Fatalf("expected a completed reaper pass, got status=%s err=%v", got, err)
				}
				f.state = "present"
				if tc.reassigned {
					seedReceipt(t, s, pool, "replacement", seeded{
						reaperScope, PurposeRehearsal, "ref-1", false, ""})
				}
				if tc.cancelled {
					cancel()
				}
			}
			c, err := p.Create(caller, CloneSpec{})
			if c.ID != "" || err == nil || strings.Contains(err.Error(), "ref-1") ||
				f.deletes != tc.wantDeletes {
				t.Fatalf("late create calls=%d, want %d, err=%v", f.deletes, tc.wantDeletes, err)
			}
		})
	}
}

func TestCleanupFreshCancelledCreation(t *testing.T) {
	private := errors.New("private provider details")
	for _, tc := range []struct {
		name, wantStatus string
		replaceHolder    bool
		deleteErr        error
		wantDeletes      int
	}{
		{"unchanged", StatusFailed, false, nil, 1},
		{"changed", StatusCreating, true, nil, 0},
		{"delete_error", StatusCreating, false, private, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, pool, ctx := receiptStore(t)
			caller, cancel := context.WithCancel(ctx)
			defer cancel()
			f := &slowCreate{cleanupFake: cleanupProvider("present"), visible: true}
			f.deleteErr = tc.deleteErr
			f.beforeReply = func() {
				if tc.replaceHolder {
					_, err := pool.Exec(ctx, `UPDATE sage.clone_instances SET holder_id='other'
						WHERE id=$1`, onlyReceipt(t, pool).ID)
					if err != nil {
						t.Fatal(err)
					}
				}
				cancel()
			}
			p := holderReceipting(t, f, s, holderConfig("maker", ctx))
			c, err := p.Create(caller, CloneSpec{})
			r := onlyReceipt(t, pool)
			if c.ID != "" || !errors.Is(err, context.Canceled) ||
				strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "ref-1") ||
				f.deletes != tc.wantDeletes || r.Status != tc.wantStatus || r.Ref != "" ||
				tc.deleteErr != nil && !errors.Is(err, tc.deleteErr) ||
				tc.replaceHolder && (!errors.Is(err, errClaimLost) || f.reads != 0) {
				t.Fatalf("cancelled reply status=%s deletes=%d err=%v", r.Status, f.deletes, err)
			}
		})
	}
}
