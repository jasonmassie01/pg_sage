package sre

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Public Triggers serializes calls. An unavailable poll cannot prove recovery.
func TestSignalStateEpisodeGap(t *testing.T) {
	for _, reason := range []string{"truncated", "timeout"} {
		t.Run(reason, func(t *testing.T) {
			r := newSeqRunner()
			for i := 0; i <= 11; i++ {
				p := signalBufferPoll(i)
				if i == 3 {
					if reason == "timeout" {
						p.Status, p.Reason, p.Rows = probes.StatusError, "statement_timeout", nil
					} else {
						p.Truncated = true
					}
				}
				if i == 8 {
					p = lwPoll(8*time.Minute, "BufferShared", 0)
				}
				r.add(p)
			}
			d, _ := newDetector(t, r)
			sink := &fakeSink{}
			d.WithIncidents(sink)
			var first Trigger
			for i := 0; i <= 11; i++ {
				tr, ok := poll(t, d)[TriggerLWLock]
				if i == 2 {
					first = tr
				}
				want := i == 2 || i == 6 || i == 7
				if ok != want || (ok && (tr.IncidentID == "" || tr.IncidentID != first.IncidentID)) {
					t.Errorf("minute %d got %+v, want refresh=%v of %+v", i, tr, want, first)
				}
			}
			got := sink.all()
			if len(got) != 3 || got[1].Start != got[0].Start || got[2].IncidentID != first.IncidentID {
				t.Fatalf("episode split or lost during gap: %+v", got)
			}
		})
	}
}
