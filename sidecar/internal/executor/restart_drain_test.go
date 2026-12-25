package executor

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

func TestDrainFencesNewChangesAndCancels(t *testing.T) {
	var drain ChangeDrain
	var starts atomic.Int32
	restart := func() { starts.Add(1) }
	leave, err := drain.Enter("Add an index on orders")
	if err != nil {
		t.Fatal(err)
	}
	instance := drain.Status().Instance
	s, ok := drain.Request(false, 0, restart)
	if instance == 0 || s.Instance != instance {
		t.Fatalf("process identifier changed during drain: %+v", s)
	}
	if !ok || s.Status != "waiting" || len(s.For) != 1 || s.For[0] != "Add an index on orders" {
		t.Fatalf("busy %+v", s)
	}
	if _, err := drain.Enter("Another change"); err == nil {
		t.Fatal("accepted while waiting")
	}
	if _, ok := drain.Request(true, s.Revision+1, restart); ok {
		t.Fatal("stale confirmation")
	}
	if _, ok := drain.Cancel(); !ok {
		t.Fatal("could not cancel")
	}
	leave()
	if starts.Load() != 0 || drain.Status().Status != "idle" {
		t.Fatal("cancelled restart fired")
	}
	leave, err = drain.Enter("Work")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok = drain.Request(true, s.Revision, restart); ok {
		t.Fatal("old work was confirmed")
	}
	if _, ok = drain.Request(true, drain.Status().Revision, restart); !ok || starts.Load() != 1 {
		t.Fatal("explicit restart did not fire")
	}
	leave()
	if starts.Load() != 1 {
		t.Fatal("restart fired twice")
	}
}

func TestConcurrentDrainFiresOnce(t *testing.T) {
	var drain ChangeDrain
	var starts atomic.Int32
	var wg sync.WaitGroup
	var release []func()
	for range 80 {
		leave, err := drain.Enter("Approved change")
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, leave)
	}
	if _, ok := drain.Request(false, 0, func() { starts.Add(1) }); !ok {
		t.Fatal("could not wait")
	}
	for _, leave := range release {
		wg.Add(1)
		go func() { defer wg.Done(); leave(); leave() }()
	}
	wg.Wait()
	if starts.Load() != 1 || drain.Status().Status != "restarting" {
		t.Fatal("missed drain")
	}
	if _, ok := drain.Cancel(); ok {
		t.Fatal("cancelled a committed restart")
	}
}

func TestInflightTracksFriendlyLabelsOnly(t *testing.T) {
	var registry inflightRegistry
	_, run, err := registry.begin(context.Background(), "SELECT 'sensitive'", "Build an index")
	if err != nil {
		t.Fatal(err)
	}
	defer registry.end(run, 0)
	var found bool
	for _, label := range ProcessChanges.Status().For {
		if label == "SELECT 'sensitive'" {
			t.Fatal("SQL leaked")
		}
		if label == "Build an index" {
			found = true
		}
	}
	if !found {
		t.Fatal("inflight change missing")
	}
}
