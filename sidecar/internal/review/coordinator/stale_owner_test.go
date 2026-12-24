package coordinator

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Neither a reclaim nor a state change: only the lease or only the deadline
// passes. That alone must fence every write of the stalled owner.
func TestStaleOwnerFencedByLeaseOrDeadlineAlone(t *testing.T) {
	for _, tc := range []struct{ name, expire string }{
		{"lease", `UPDATE sage.review_investigation
  SET lease_until=now()-interval '1 second' WHERE run_id=$1`},
		{"deadline", `UPDATE sage.review_investigation
  SET deadline=now()-interval '1 second' WHERE run_id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, id := fixture(t)
			ctx := t.Context()
			ep, err := c.claim(ctx, id)
			if err != nil || ep == nil {
				t.Fatalf("claim: %+v %v", ep, err)
			}
			if _, err = c.Pool.Exec(ctx, tc.expire, id); err != nil {
				t.Fatal(err)
			}
			assertFenced(t, ep)
			assertWatchCancels(t, ep)
			v := readEpisode(t, c, id, "investigating")
			if v.Revision != ep.Revision || v.RemainingCalls != ep.Calls ||
				v.RemainingTokens != ep.Tokens || len(v.Stages) != 0 {
				t.Fatalf("stale owner changed the run: %+v", v)
			}
		})
	}
}

func assertFenced(t *testing.T, ep *episode) {
	t.Helper()
	ctx := t.Context()
	now := time.Now()
	for name, write := range map[string]func() error{
		"reserve":    func() error { return ep.reserve(ctx, 1, 0) },
		"stage":      func() error { return ep.stage(ctx, now, "probe", "done", "", nil) },
		"checkOwner": func() error { return ep.checkOwner(ctx) },
		"holdModel":  func() error { return ep.holdModel(ctx, 1, 1, 1) },
		"bindPack":   func() error { return ep.bindPack(ctx, "stale", now, now) },
		"finish":     func() error { return ep.finish(ctx, "concluded", "") },
	} {
		if err := write(); !errors.Is(err, ErrFence) {
			t.Errorf("%s by a stale owner: %v", name, err)
		}
	}
}

func assertWatchCancels(t *testing.T, ep *episode) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	stop := make(chan struct{})
	defer close(stop)
	go ep.watch(ctx, cancel, stop)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("watch kept a stale owner running")
	}
	if !errors.Is(context.Cause(ctx), ErrFence) {
		t.Fatalf("watch cause: %v", context.Cause(ctx))
	}
}
