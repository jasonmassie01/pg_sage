package drill

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/clone"
)

func TestStartNowHoldsSameSlotAsPass(t *testing.T) {
	s := &Scheduler{MaxConcurrent: 1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate := func(ctx context.Context) { <-ctx.Done() }
	a := Target{Database: "shop", Enabled: true, Kind: clone.KindBranch, Run: gate}
	b := a
	b.Database = "billing"
	if err := s.StartNow(ctx, a); err != nil || len(s.Running()) != 1 {
		t.Fatalf("start %v", err)
	}
	if !errors.Is(s.StartNow(ctx, a), ErrRunning) {
		t.Fatal("duplicate admitted")
	}
	if !errors.Is(s.StartNow(ctx, b), ErrBusy) {
		t.Fatal("exceeded fleet limit")
	}
	if got := s.start(ctx, []Target{b}); len(got) != 0 {
		t.Errorf("scheduled around manual: %v", got)
	}
	cancel()
	s.Wait()
	if len(s.Running()) != 0 || !errors.Is(s.StartNow(ctx, a), context.Canceled) {
		t.Error("slot leaked or accepted canceled request")
	}
	for _, target := range []Target{{}, {Database: "a", Kind: clone.KindFullCopy, Run: gate},
		{Database: "a", Kind: clone.KindBranch, Run: gate}} {
		if s.StartNow(context.Background(), target) == nil {
			t.Fatal("accepted disabled target")
		}
	}
}
