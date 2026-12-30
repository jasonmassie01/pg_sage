package rca

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Samples belong to one serial watcher. The recorder and concurrent delivery
// tests exercise the shared engine. The DB check runs the actual catalog read.
func TestOnCallBacklogThresholds(t *testing.T) {
	t.Parallel()
	now := time.Unix(1800000000, 0)
	s := backlogSample{pid: 511, seconds: 7199, slot: "export", position: "0/A", retained: 1 << 30}
	var w BacklogWatch
	q, slot := w.observe(s, now)
	if q.Active || slot.Active || !q.Known || slot.Known {
		t.Fatalf("short or unconfirmed samples: %+v %+v", q, slot)
	}
	s.seconds++
	s.retained++
	q, slot = w.observe(s, now.Add(15*time.Second))
	if !q.Active || !q.Known || !strings.Contains(q.Title, "511") ||
		!strings.Contains(q.Title, "7200") || q.Signal != "long_query" {
		t.Fatalf("missing active statement: %+v", q)
	}
	if !slot.Active || !slot.Known || !strings.Contains(slot.Title, "export") ||
		!strings.Contains(slot.Title, "1024") || slot.Signal != "slot_stalled" {
		t.Fatalf("missing stalled slot: %+v", slot)
	}
	s.position = "0/B"
	s.retained++
	s.pid, s.seconds = 0, 0
	q, slot = w.observe(s, now.Add(30*time.Second))
	if slot.Active || !slot.Known || !q.Known || q.Active ||
		q.ClearAfter != time.Minute || slot.ClearAfter != time.Minute {
		t.Fatalf("progress or completion ignored: %+v %+v", q, slot)
	}
}

func TestOnCallBacklogDoesNotGuess(t *testing.T) {
	t.Parallel()
	now := time.Unix(1800000000, 0)
	first := backlogSample{slot: "ship", position: "0/A", retained: 2 << 30}
	for _, which := range []string{"same", "lost", "older", "small", "restart", "new", "gap",
		"unreadable", "clock"} {
		var w BacklogWatch
		w.observe(first, now)
		next, at := first, now.Add(15*time.Second)
		next.retained++
		switch which {
		case "same":
			next.retained--
		case "lost":
			next.position = ""
		case "older":
			at = now.Add(-time.Second)
		case "small":
			next.retained = 1<<30 - 1
		case "restart":
			next.position = "0/B"
		case "new":
			next.slot = "new"
		case "gap":
			at = now.Add(time.Minute)
		case "unreadable":
			next.unknown = true
		case "clock":
			at = time.Time{}
		}
		next.pid, next.seconds = -2, 9000
		q, slot := w.observe(next, at)
		if q.Active || slot.Active || (which == "unreadable" && (q.Known || slot.Known)) {
			t.Fatalf("%s invented a diagnosis: %+v %+v", which, q, slot)
		}
	}
}

func TestOnCallBacklogCatalog(t *testing.T) {
	pool, ctx := lifecycleDB(t)
	var w BacklogWatch
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := w.Check(cancelled, pool, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled query lost its cause: %v", err)
	}
	q, slot, err := w.Check(ctx, pool, false)
	if err != nil || q.Active || slot.Active || slot.Known || q.Subject == "" ||
		q.At.IsZero() || q.Recovery == "" || slot.Recovery == "" {
		t.Fatalf("non-owner fixture: %+v %+v %v", q, slot, err)
	}
	q, slot, err = w.Check(ctx, pool, true)
	if err != nil || q.Active || slot.Active || slot.Subject == "" || slot.At.IsZero() {
		t.Fatalf("unexpected alert on quiet fixture: %+v %+v %v", q, slot, err)
	}
}
