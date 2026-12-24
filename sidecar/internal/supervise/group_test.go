package supervise

import (
	"context"
	"testing"
	"time"
)

func TestGroupBoundsWorkersCoalescesSameIDAndStops(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan int, 9)
	done := make(chan int, 9)
	g := New(parent, 4, func(ctx context.Context, id int) {
		started <- id
		<-ctx.Done()
		done <- id
	})
	if g.Submit(0) {
		t.Fatal("accepted missing member")
	}
	for id := 1; id <= 5; id++ {
		if !g.Submit(id) || g.Submit(id) {
			t.Fatalf("duplicate member %d", id)
		}
	}
	var first int
	for i := range 4 {
		select {
		case id := <-started:
			if i == 0 {
				first = id
			}
		case <-time.After(2 * time.Second):
			t.Fatal("slot did not start")
		}
	}
	select {
	case id := <-started:
		t.Fatalf("fifth started %d", id)
	default:
	}
	g.Stop(first)
	select {
	case id := <-done:
		if id != first {
			t.Fatalf("wrong cancelled member %d", id)
		}
	case <-time.After(time.Second):
		t.Fatal("did not cancel")
	}
	select {
	case id := <-started:
		if id == first {
			t.Fatal("cancelled member came back")
		}
	case <-time.After(time.Second):
		t.Fatal("vacant slot not filled")
	}
	cancel()
	g.Wait()
	if len(done) != 4 || g.Submit(6) {
		t.Fatalf("shutdown failed: %d", len(done))
	}
}

// A completed drain closes admission even in the gap before cancellation.
// There must never be another Add against the WaitGroup once draining.
func TestGroupWaitEndsAdmission(t *testing.T) {
	g := New(t.Context(), 1, func(context.Context, int) { t.Error("ran after shutdown") })
	g.Wait()
	if g.Submit(1) {
		t.Fatal("accepted a worker after shutdown")
	}
	g.Wait()
}
