package collector

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/schema"
)

func runForRecheck(t *testing.T, c *Collector) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return ctx
}

func TestCheckAgainHonorsLoadAndCancellation(t *testing.T) {
	c, _ := breakerCollector(t, &fakeLoadDB{ratio: 0.97})
	ctx := runForRecheck(t, c)
	if err := c.CheckAgain(ctx); !errors.Is(err, ErrCycleSkipped) || c.LatestSnapshot() != nil {
		t.Fatalf("recheck bypassed the load limit: %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.CheckAgain(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled recheck: %v", err)
	}
	if err := new(Collector).CheckAgain(ctx); err == nil {
		t.Fatal("uninitialized collector accepted a refresh")
	}
}

func TestCheckAgainCollectsNewSnapshot(t *testing.T) {
	pool := testPool(t)
	if err := schema.Bootstrap(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	c := New(pool, testConfig(), serverVersion(t, pool), new(logRecorder).log)
	c.loadDB = &fakeLoadDB{}
	ctx := runForRecheck(t, c)
	if err := c.CheckAgain(ctx); err != nil {
		t.Fatal(err)
	}
	curr, prev := c.LatestSnapshot(), c.PreviousSnapshot()
	if curr == nil || prev == nil || !curr.CollectedAt.After(prev.CollectedAt) {
		t.Fatal("recheck did not collect after the startup snapshot")
	}
}
