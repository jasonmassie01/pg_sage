package executor

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The admission callback runs before the lease. Expiry here must not start
// an operation, even when a best-effort observer returns success on timeout.
func TestApplyAdmissionDeadline(t *testing.T) {
	e, gate := applyExecutor(30, 0)
	gate.lockCeiling = 40
	probe := &applyProbe{}
	intent := probe.intent()
	intent.Admit = func(ctx context.Context, _ int64) error {
		expires, ok := ctx.Deadline()
		if !ok || time.Until(expires) > 40*time.Millisecond {
			t.Fatal("admission did not receive the policy limit")
		}
		<-ctx.Done()
		return nil
	}
	id, err := e.Apply(t.Context(), intent)
	if !errors.Is(err, context.DeadlineExceeded) || id != 0 || probe.executed.Load() != 0 ||
		probe.verified.Load() != 0 || len(gate.remaining) != 1 {
		t.Fatalf("expired admission id=%d error=%v calls=%v", id, err, gate.remaining)
	}
}

// A shorter parent deadline wins, a missing or invalid policy keeps the
// configured limit, and neither can silently disable the preflight bound.
func TestApprovalStageBudget(t *testing.T) {
	for _, tc := range []struct {
		lock, policy, outer, want int
	}{
		{1000, 300, 10000, 300},
		{300, 1000, 10000, 300},
		{300, -1, 10000, 300},
		{0, 0, 10000, 5000},
		{1000, 500, 200, 200},
	} {
		e, _ := applyExecutor(60, 0)
		e.cfg.Safety.LockTimeoutMs = tc.lock
		started := time.Now()
		parent, stop := context.WithTimeout(t.Context(), time.Duration(tc.outer)*time.Millisecond)
		d := ActionPolicyDecision{LockCeilingMS: int64(tc.policy)}
		child, cancel := e.approvalStage(parent, d)
		expires, ok := child.Deadline()
		end := time.Now()
		cancel()
		stop()
		want := time.Duration(tc.want) * time.Millisecond
		if !ok || expires.Before(started.Add(want)) || expires.After(end.Add(want)) {
			t.Fatalf("budget %+v got deadline %v after start", tc, expires.Sub(started))
		}
	}
}
