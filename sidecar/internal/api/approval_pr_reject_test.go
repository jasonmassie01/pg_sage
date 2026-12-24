package api

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/codehost"
	"github.com/pg-sage/sidecar/internal/codehost/codehosttest"
	"github.com/pg-sage/sidecar/internal/gitops"
)

// Insert a competing commit exactly while the poller waits for the PR state.
type rejectRaceHost struct {
	*codehosttest.Fake
	compete func()
}

func (h *rejectRaceHost) PRState(ctx context.Context, repo string,
	n int) (codehost.PRStatus, error) {
	if h.compete != nil {
		h.compete()
		h.compete = nil
	}
	return h.Fake.PRState(ctx, repo, n)
}

func TestApprovalRejectDuringPRPoll(t *testing.T) {
	for _, cause := range []string{"changed", "republished", "unchanged"} {
		t.Run(cause, func(t *testing.T) {
			f := newPRQueueFixture(t)
			id := f.propose(t, "ANALYZE public.items")
			host := &rejectRaceHost{Fake: codehosttest.New()}
			prs := &gitops.ApprovalPRs{Host: host, Pool: f.pool, Queue: f.q,
				Users:  &gitops.DirectoryUsers{Pool: f.pool, Root: t.TempDir()},
				Config: gitops.ApprovalPRConfig{Repo: "test/config", Path: "approvals/"}}
			if result, err := prs.Sync(f.ctx); err != nil || result.Opened != 1 {
				t.Fatalf("opening fake PR, %+v, err %v", result, err)
			}
			if err := host.ClosePR(f.ctx, "test/config", 1); err != nil {
				t.Fatal(err)
			}
			host.compete = func() {
				switch cause {
				case "changed":
					if _, err := f.pool.Exec(f.ctx, `UPDATE sage.action_queue
						SET rollback_sql = 'SELECT 3' WHERE id = $1`, id); err != nil {
						t.Fatal(err)
					}
				case "republished":
					f.q.Mgr.RegisterInstance(f.q.Mgr.GetInstance("orders"))
				}
			}
			if r, err := prs.Sync(f.ctx); err != nil || host.compete != nil || r.Decided != 1 {
				t.Fatalf("poll %+v, err %v, PR read %t", r, err, host.compete == nil)
			}
			checkPRRejection(t, f, id, cause)
		})
	}
}

func checkPRRejection(t *testing.T, f prQueueFixture, id int, cause string) {
	t.Helper()
	want, reason, state := "pending", "", gitops.PRStateSuperseded
	if cause == "unchanged" {
		want, reason, state = "rejected", "closed in test/config#1", gitops.PRStateRejected
	}
	q, err := f.as.GetByID(f.ctx, id)
	if err != nil || q.Status != want || q.Reason != reason {
		t.Fatalf("queue did not retain %s after %s, err %v", want, cause, err)
	}
	pr, err := gitops.LookupApprovalPR(f.ctx, f.pool, "orders", id)
	if err != nil || pr == nil || pr.State != state || pr.DecidedAt == nil {
		t.Fatalf("PR did not record %s after %s, err %v", state, cause, err)
	}
}

// A decision concurrent with listing must not hide unrelated work from the
// next poll's opening pass. A later poll may safely pick up the fresh revision.
func TestApprovalRejectPRKeepsUnrelatedWork(t *testing.T) {
	f := newPRQueueFixture(t)
	changed := f.propose(t, "ANALYZE public.items")
	other := f.propose(t, "ANALYZE public.orders")
	fx := &cardFixture{pool: f.pool, exec: f.q.Mgr.GetInstance("orders").Executor}
	withCardRowHook(t, fx, func() {
		_, err := f.pool.Exec(f.ctx, `UPDATE sage.action_queue
			SET rollback_sql = 'SELECT 4' WHERE id = $1`, changed)
		if err != nil {
			t.Fatal(err)
		}
	})
	f.q.Mgr = fx.mgr
	items, err := f.q.Pending(f.ctx)
	if err != nil || len(items) != 1 || items[0].Card.QueueID != other {
		t.Fatalf("unrelated pending change hidden, items %d, err %v", len(items), err)
	}
	items, err = f.q.Pending(f.ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("next poll failed to recover the current revision, items %d err %v", len(items), err)
	}
}
