package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/policy"
)

// Exercise the actual registry. The PostgreSQL execution tests cover protocol cancellation.
func TestScopedAgentStopLeavesUnrelatedWorkAlone(t *testing.T) {
	e := &Executor{}
	start := func(id string) *inflightRun {
		ctx := t.Context()
		if id != "" {
			ctx = policy.WithPrincipalRef(ctx, policy.PrincipalRef{ID: id})
		}
		_, run, err := e.inflight.begin(ctx, "apply")
		if err != nil || run == nil {
			t.Fatalf("begin %q: %v", id, err)
		}
		t.Cleanup(func() { e.inflight.end(run, 0) })
		return run
	}
	first, second, human := start("one"), start("two"), start("")
	if _, err := e.CancelFor(t.Context(), ""); err == nil {
		t.Fatal("empty scope was accepted")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	go func() {
		for first.stopCause() == nil && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		e.inflight.end(first, 9)
	}()
	n, err := e.CancelFor(ctx, "one")
	if err != nil || n != 1 || !errors.Is(first.stopCause(), ErrEmergencyStop) {
		t.Fatalf("cancelled %d, reason %v, error %v", n, first.stopCause(), err)
	}
	if second.stopCause() != nil || human.stopCause() != nil {
		t.Fatal("scoped cancellation affected an unrelated run")
	}
	start("other")
	if n, err := e.CancelFor(ctx, "one"); err != nil || n != 0 {
		t.Fatalf("repeated stop counted completed work: %d %v", n, err)
	}
}
