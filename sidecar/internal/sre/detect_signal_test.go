package sre

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Triggers already serializes polls. These sequences require strict observation order.
func signalBufferPoll(i int) probes.Result {
	p := lwPoll(time.Duration(i)*time.Minute, "BufferShared", 8)
	p.Rows[0]["wait_event_type"] = "Buffer"
	return p
}

func TestSignalPG19MixedWaitStreaks(t *testing.T) {
	d, _ := newDetector(t, newSeqRunner().add(
		lwPoll(0, "WALWrite", 8), lwPoll(time.Minute, "LockManager", 8),
		signalBufferPoll(2), signalBufferPoll(3), signalBufferPoll(4),
	))
	for i := 0; i < 5; i++ {
		tr, ok := poll(t, d)[TriggerLWLock]
		if ok != (i == 4) || (ok && tr.Subject != "Buffer contention") {
			t.Fatalf("poll %d triggered %+v, want only a buffer alert on poll five", i+1, tr)
		}
	}
}

func TestSignalPG19SustainedWaitBehindSpikes(t *testing.T) {
	r := newSeqRunner()
	for i, event := range []string{"WALWrite", "LockManager", "SubtransSLRU"} {
		p := signalBufferPoll(i)
		spike := lwPoll(time.Duration(i)*time.Minute, event, 9)
		p.Rows = append(spike.Rows, p.Rows...)
		for _, row := range p.Rows {
			row["active_backends"] = int64(17)
		}
		r.add(p)
	}
	d, _ := newDetector(t, r)
	sink := &fakeSink{}
	d.WithIncidents(sink)
	for i := 0; i < 3; i++ {
		if _, ok := poll(t, d)[TriggerLWLock]; ok != (i == 2) {
			t.Fatalf("poll %d trigger = %t, want first episode on poll three", i+1, ok)
		}
	}
	got := sink.all()
	if len(got) != 1 || !strings.Contains(got[0].Evidence, "8 backends") ||
		!strings.Contains(got[0].Evidence, "Buffer BufferShared") ||
		!strings.Contains(got[0].Summary, "shared buffers") {
		t.Fatalf("episodes = %+v, want evidence for the sustained class only", got)
	}
}

func TestSignalPG19TruncatedWaitBreaksStreak(t *testing.T) {
	partial := signalBufferPoll(2)
	partial.Truncated = true
	d, _ := newDetector(t, newSeqRunner().add(
		signalBufferPoll(0), signalBufferPoll(1), partial,
		signalBufferPoll(3), signalBufferPoll(4), signalBufferPoll(5),
	))
	for i := 0; i < 6; i++ {
		if _, ok := poll(t, d)[TriggerLWLock]; ok != (i == 5) {
			t.Fatalf("poll %d trigger = %t, want three complete new readings", i+1, ok)
		}
	}
}

func TestSignalPG19TruncatedWaitDecode(t *testing.T) {
	p := signalBufferPoll(0)
	p.Truncated = true
	for _, rows := range [][]probes.Row{p.Rows, nil} {
		p.Rows = rows
		groups, err := probes.WaitGroups(p)
		if groups != nil || err == nil || !strings.Contains(err.Error(), "truncat") {
			t.Errorf("rows %d yielded %v, %v, want explicit truncation error", len(rows), groups, err)
		}
	}
}
