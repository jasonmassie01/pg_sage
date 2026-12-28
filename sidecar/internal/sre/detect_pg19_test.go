package sre

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/causal"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Only the three PG19 content modes are the successor to LWLock BufferContent.
// BufferCleanup is a pin wait. A similarly named wait under another type must
// not be combined with real buffer locks.
func TestPG19BufferDetectorPeak(t *testing.T) {
	groups := []probes.WaitGroup{
		{Type: "Buffer", Event: "BufferShared", Backends: 2},
		{Type: "Buffer", Event: "BufferShareExclusive", Backends: 3},
		{Type: "Buffer", Event: "BufferExclusive", Backends: 4},
		{Type: "Buffer", Event: "BufferCleanup", Backends: 10},
		{Type: "Buffer", Event: "WALWrite", Backends: 11},
		{Type: "LWLock", Event: "BufferExclusive", Backends: 12},
		{Type: "IO", Event: "BufferShared", Backends: 13},
		{Type: "LWLock", Event: "WALWrite", Backends: 8},
	}
	n, id, event := lwlockPeak(groups)
	if n != 9 || id != causal.BufferContention || event != "BufferExclusive" {
		t.Fatalf("peak %d, class %s, event %s, wanted 9 buffer waits led by exclusive", n, id, event)
	}
}

func TestPG19BufferTriggerConsecutivePolls(t *testing.T) {
	r := newSeqRunner()
	for i, n := range []int64{8, 7, 8, 8, 8} {
		p := lwPoll(time.Duration(i)*time.Second, "BufferShared", n)
		p.Rows[0]["wait_event_type"] = "Buffer"
		r.add(p)
	}
	d, _ := newDetector(t, r)
	for i := 0; i < 5; i++ {
		sample, ok := d.pollLWLock(context.Background())
		if !ok || sample.cond != (i == 4) {
			t.Fatalf("poll %d produced %+v (ok %v), want only the fifth poll to fire", i+1, sample, ok)
		}
		if i == 4 && (!strings.Contains(sample.evidence, "BufferShared") ||
			strings.Contains(sample.evidence, "LWLock BufferShared")) {
			t.Errorf("evidence misidentified the PostgreSQL wait: %s", sample.evidence)
		}
	}
}
