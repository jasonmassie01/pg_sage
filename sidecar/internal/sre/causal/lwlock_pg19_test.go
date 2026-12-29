package causal

import (
	"strings"
	"testing"
)

// Parallel subtests use independent observations. No database access occurs here.
// The driver decodes the same row shape returned by the active-backend probe.
func TestPG19BufferCausalEvidence(t *testing.T) {
	for _, mode := range []string{"BufferShared", "BufferExclusive", "BufferShareExclusive"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			hot := []wait{{"Buffer", mode, 0, 12}, cpu(18)}
			d := DiagnoseLWLock(samples(hot, hot, hot))
			wantRoot(t, d, BufferContention)
			wantFact(t, d.Root.Support, "L3", mode)
			wantFact(t, d.Observed, "L3", mode)
			if !strings.Contains(d.Root.Subject, mode) || strings.Contains(d.Root.Subject, "LWLock") {
				t.Errorf("subject lost the actual buffer event type: %q", d.Root.Subject)
			}
		})
	}
}

func TestPG19BufferDiagnosticThreshold(t *testing.T) {
	hot := []wait{{"Buffer", "BufferExclusive", 7, 2}, {"Buffer", "BufferShared", 7, 2}}
	cold := []wait{cpu(30)}
	d := DiagnoseLWLock(samples(hot, hot, cold, cold))
	wantRoot(t, d, BufferContention)
	if d.Root.Subject != "queryid 7" {
		t.Errorf("unexpected attribution for mixed modes: %q", d.Root.Subject)
	}
	wantInconclusive(t, DiagnoseLWLock(samples(hot, cold, cold, cold)))
	other := []wait{{"Buffer", "BufferCleanup", 12, 24}, {"LWLock", "BufferShared", 0, 6}}
	decoy := DiagnoseLWLock(samples(other, other, other))
	wantInconclusive(t, decoy)
	wantStatus(t, decoy, BufferContention, StatusRuledOut)
	old := []wait{{"LWLock", "BufferContent", 0, 9}}
	wantRoot(t, DiagnoseLWLock(samples(old, old)), BufferContention)
}
