package checkup

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCheckAgainJoinsOneRunPerTarget(t *testing.T) {
	var group Runs
	var starts atomic.Int32
	start := make(chan struct{})
	now := time.Now()
	work := func(ctx context.Context) error { starts.Add(1); <-start; return errors.New("offline") }
	var wg sync.WaitGroup
	handles := make([]string, 12)
	for i := range handles {
		wg.Add(1)
		go func() { defer wg.Done(); handles[i] = group.Start("shop", now, work).ID }()
	}
	wg.Wait()
	for _, h := range handles {
		if h == "" || h != handles[0] {
			t.Fatalf("parallel calls: %v", handles)
		}
	}
	close(start)
	deadline := time.Now().Add(time.Second)
	for group.Latest("shop").Running && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if status := group.Start("shop", now.Add(5*time.Second), work); status.ID != handles[0] ||
		status.Running || !status.Failed || starts.Load() != 1 {
		t.Fatalf("lost failure: %+v", status)
	}
	if group.Latest("other").ID != "" {
		t.Fatal("database isolation")
	}
	if got := group.Start("shop", now.Add(time.Minute), work); got.ID == handles[0] {
		t.Fatal("stale run")
	}
}
