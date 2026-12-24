package action

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestProposalCadence(t *testing.T) {
	const fast = 5 * time.Second
	var p actionPace
	for i, want := range []time.Duration{fast, fast, time.Minute, time.Minute} {
		if got := p.next(fast, false, nil); got != want {
			t.Fatalf("idle round %d = %s, want %s", i, got, want)
		}
	}
	if got := p.next(fast, true, nil); got != fast || p.empty != 0 {
		t.Fatalf("work failed to restore a short poll: %s, empty %d", got, p.empty)
	}
	p.empty = 3
	if got := p.next(fast, false, errors.New("store unavailable")); got != fast || p.empty != 0 {
		t.Fatalf("error failed to restore a short poll: %s, empty %d", got, p.empty)
	}
	p.empty = 3
	if got := p.next(2*time.Minute, false, nil); got != 2*time.Minute {
		t.Fatalf("configured interval shortened to %s", got)
	}
}

func TestProposalWakesStayLocalAndKeepRecoveryFast(t *testing.T) {
	h := newActionHarness(t, nil)
	c := h.actions.svc.Coordinator()
	var group sync.WaitGroup
	for i := 0; i < 32; i++ {
		group.Add(1)
		go func() { defer group.Done(); c.WakeActions() }()
	}
	group.Wait()
	if len(c.ActionReady()) != 1 {
		t.Fatal("concurrent wakeups must coalesce")
	}
	<-c.ActionReady()
	p := h.requested(t)
	if len(c.ActionReady()) != 1 {
		t.Fatal("proposal write did not wake the reader")
	}
	<-c.ActionReady()
	if _, err := h.actions.RunApproved(h.ctx, h.approved(t, p, 3), 3); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if len(c.ActionReady()) != 1 {
		t.Fatal("recovery start did not wake the reader")
	}
	active, err := h.actions.pass(h.ctx)
	if err != nil || !active {
		t.Fatalf("future recovery sample counted as idle: %t %v", active, err)
	}
	got := h.proposal(t, p.ID)
	if got.Recovery.State != RecoveryObserving || len(got.Recovery.Samples) != 0 {
		t.Fatalf("recovery sampled early: %+v", got.Recovery)
	}
}
