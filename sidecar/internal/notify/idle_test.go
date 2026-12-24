package notify

import (
	"errors"
	"testing"
	"time"
)

func TestIdleOutboxCadence(t *testing.T) {
	var idle int
	const fast = 5 * time.Second
	for n, want := range []time.Duration{fast, fast, time.Minute, time.Minute} {
		if got := outboxCadence(&idle, fast, DrainResult{}, nil); got != want {
			t.Fatalf("idle %d got %s want %s", n, got, want)
		}
	}
	for _, result := range []DrainResult{{Sent: 1}, {Retried: 1}, {Failed: 1}, {Reminders: 1}, {Cancelled: 1}} {
		idle = 3
		if outboxCadence(&idle, fast, result, nil) != fast || idle != 0 {
			t.Fatalf("slow after %+v", result)
		}
	}
	idle = 3
	if outboxCadence(&idle, fast, DrainResult{}, errors.New("lost database")) != fast || idle != 0 {
		t.Fatal("failed read counted as idle")
	}
	d := NewDispatcherWithStore(nil, nil)
	for range 50 {
		d.Wake()
	}
	if len(d.wake) != 1 {
		t.Fatal("wakes must coalesce")
	}
}
