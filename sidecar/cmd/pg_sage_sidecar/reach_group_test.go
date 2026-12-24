package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/reach"
)

func TestGroupOnlyReportsWhenAllRecovered(t *testing.T) {
	var clusters reachGroups
	var pages []notify.Event
	var mu sync.Mutex
	send := func(e notify.Event) bool { mu.Lock(); defer mu.Unlock(); pages = append(pages, e); return true }
	x := clusters.join("same:5432", "x", nil)
	y := clusters.join("same:5432", "y", nil)
	z := clusters.join("other:5432", "z", nil)
	defer x.leave()
	defer y.leave()
	defer z.leave()
	now := time.Now().UTC()
	s := reach.Status{Since: now, Checked: now.Add(21 * time.Second), Open: true, Down: true, Cause: reach.Refused}
	var wg sync.WaitGroup
	for _, m := range []*reachMember{x, y, z} {
		wg.Go(func() { m.observe(s, send) })
	}
	wg.Wait()
	if len(pages) != 2 {
		t.Fatalf("got %d pages", len(pages))
	}
	var group notify.Event
	for _, p := range pages {
		if strings.Contains(p.Subject, "2 databases") {
			group = p
		}
	}
	if group.DedupKey != "many_unreachable:same:5432" || group.Resolve {
		t.Fatalf("%+v", pages)
	}
	s.Closed = true
	s.Down = false
	s.Open = false
	s.Recovered = now.Add(60 * time.Second)
	x.observe(s, send)
	if len(pages) != 2 {
		t.Fatal("closed on first database")
	}
	y.observe(s, send)
	if len(pages) != 3 || !pages[2].Resolve || pages[2].DedupKey != group.DedupKey {
		t.Fatalf("no same-key resolution: %+v", pages)
	}
}

func TestSingleServerFailureDoesNotWaitPastWindow(t *testing.T) {
	var clusters reachGroups
	a := clusters.join("app:1", "one", nil)
	b := clusters.join("app:1", "two", nil)
	defer a.leave()
	defer b.leave()
	start := time.Now()
	status := reach.Status{Open: true, Down: true, Since: start, Checked: start.Add(21 * time.Second),
		Cause: reach.Timeout}
	attempts := 0
	send := func(e notify.Event) bool { attempts++; return attempts > 1 }
	a.observe(status, send)
	if attempts != 0 {
		t.Fatal("did not wait for second database")
	}
	status.Checked = start.Add(30 * time.Second)
	for range 3 {
		a.observe(status, send)
	}
	if attempts != 2 {
		t.Fatalf("retry attempts=%d", attempts)
	}
}

func TestRestartOnlySendsRecoveryForSealedPage(t *testing.T) {
	var clusters reachGroups
	m := clusters.join("host:5432", "shop", []string{"shop"})
	defer m.leave()
	now := time.Now().UTC()
	s := reach.Status{Open: true, Down: true, Since: now, Checked: now, Cause: reach.Refused}
	var got []notify.Event
	send := func(e notify.Event) bool { got = append(got, e); return true }
	m.observe(s, send)
	s.Closed = true
	s.Open = false
	s.Down = false
	s.Recovered = now.Add(time.Minute)
	m.observe(s, send)
	if len(got) != 1 || !got[0].Resolve || got[0].DedupKey != "database_unreachable:shop" {
		t.Fatalf("lost recovery: %+v", got)
	}
}
