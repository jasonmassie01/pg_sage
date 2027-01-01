package causal

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// The input order is deterministic. Identical samples or duplicate times cannot
// independently attest duration, even if a consumer gives them different IDs.
func TestSignalStateWaitEvidenceGaps(t *testing.T) {
	hot := []wait{{"Buffer", "BufferShared", 7, 8}, cpu(22)}
	cold := []wait{cpu(30)}
	for _, fault := range []string{"timeout", "bad count", "same instant", "same evidence"} {
		for _, active := range []bool{false, true} {
			first := cold
			if active {
				first = hot
			}
			obs := samples(first, cold, cold, cold)
			reason := "statement_timeout"
			switch fault {
			case "timeout":
				for i := 2; i < 4; i++ {
					obs[i] = failedObs(obs[i].EvidenceID, probes.LWLockWaits,
						probes.StatusError, reason)
				}
			case "bad count":
				reason = "unreadable_sample"
				for i := 2; i < 4; i++ {
					obs[i].Result.Rows[0]["backends"] = "broken"
				}
			default:
				reason = "duplicate_sample"
				obs = samples(first, first)
				if fault == "same instant" {
					obs[1].Result.ObservedAt = obs[0].Result.ObservedAt
				} else {
					obs[1].EvidenceID = obs[0].EvidenceID
				}
			}
			t.Run(fault+"/"+first[0].typ, func(t *testing.T) {
				d := DiagnoseLWLock(obs)
				wantInconclusive(t, d)
				wantMissing(t, d, probes.LWLockWaits, reason)
				if len(d.RuledOut) != 0 {
					t.Fatalf("incomplete coverage excluded %v", d.RuledOut)
				}
			})
		}
	}
}

func TestSignalStateSingleSpike(t *testing.T) {
	for _, hot := range []wait{{"Buffer", "BufferShared", 7, 8}, walWrite(8, 7)} {
		d := DiagnoseLWLock(samples([]wait{hot, cpu(22)}, []wait{cpu(30)}))
		wantInconclusive(t, d)
	}
}

func TestSignalStateWaitCitations(t *testing.T) {
	// The peak is L2. Query 7 accounts for 9 of 17 waits and is busiest in L1.
	first := []wait{{"Buffer", "BufferShared", 7, 8}, cpu(22)}
	peak := []wait{{"Buffer", "BufferShared", 7, 1}, {"Buffer", "BufferShared", 0, 8}, cpu(21)}
	cold := []wait{cpu(30)}
	d := DiagnoseLWLock(samples(first, peak, cold, cold))
	wantRoot(t, d, BufferContention)
	if d.Root.Subject != "queryid 7" {
		t.Fatalf("lost query attribution: %+v", d.Root)
	}
	wantFact(t, d.Root.Support, "L2", "peak")
	wantFact(t, d.Root.Support, "L1", "queryid 7")
	for _, fs := range [][]Fact{d.Root.Support, d.Observed} {
		refs := map[string]bool{}
		for _, f := range fs {
			if f.EvidenceID == "L1" || f.EvidenceID == "L2" {
				refs[f.EvidenceID] = true
				continue
			}
			if strings.Contains(f.Text, "BufferShared") || strings.Contains(f.Text, "queryid 7") ||
				strings.Contains(f.Text, "peak 9") {
				t.Errorf("cold sample cited for activity: %+v", f)
			}
		}
		if len(refs) != 2 {
			t.Errorf("missing independent hot samples: %+v", fs)
		}
	}
}
