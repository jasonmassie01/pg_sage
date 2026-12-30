package drill

import (
	"strings"
	"testing"
	"time"
)

// Verify both the operator message and stored evidence after a protocol truncated
// the recovery point to seconds. Each rig uses an isolated source and clone.
func TestRecoveryEvidenceSubsecondMarker(t *testing.T) {
	for _, x := range []struct {
		name            string
		request, marker int
		phrase          string
	}{
		{"later", 200, 800, "marker followed the request"},
		{"before", 800, 200, "marker was 1 s old"},
		{"same", 800, 800, "marker was 0 s old"},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newRig(t, fixtureSQL, true, -time.Duration(x.marker)*time.Millisecond)
			d := r.drill(t, "fraction-"+x.name)
			d.Now = func() time.Time {
				return r.recoveryPoint.Add(time.Duration(x.request) * time.Millisecond)
			}
			res, err := d.Run(t.Context())
			if err != nil || !res.Passed || res.RPOSeconds == nil || *res.RPOSeconds != 0 {
				t.Fatalf("pass=%v, err=%v, expected marker in the backup second", res.Passed, err)
			}
			stored, err := d.Store.LastPassedResult(t.Context(), d.Database)
			if err != nil || stored == nil || stored.RecoverySummary != res.RecoverySummary ||
				!strings.Contains(res.RecoverySummary, x.phrase) {
				t.Errorf("wrong marker order, got %q, want %q, err=%v",
					res.RecoverySummary, x.phrase, err)
			}
		})
	}
}

func TestRecoveryEvidenceFutureRead(t *testing.T) {
	t.Parallel()
	later := passedAt(recNow.Add(time.Microsecond), 600)
	rec := Classify(later.Database, later, later, "", recNow)
	if rec.Status != RecoverUnknown || !strings.Contains(rec.Reason, "clock") ||
		strings.Contains(rec.Reason, "35 days") || rec.NextRestore != nil {
		t.Errorf("future result became %q with %q", rec.Status, rec.Reason)
	}
	settled := Classify(later.Database, later, later, "", later.FinishedAt)
	if settled.Status != RecoverPassed || settled.LastPass != later {
		t.Errorf("lost the pass once the read clock reached it, got %q", settled.Status)
	}
}

func TestRecoveryEvidenceTooShort(t *testing.T) {
	t.Parallel()
	rows := recentRecoveries()
	slow := rows[0].RequestedAt.Add(3 * time.Second)
	rows[0].ReadyAt = &slow
	rows[0].RTOSeconds = rto(2.9)
	if got := PredictRecovery(rows, recNow); got != nil {
		t.Fatalf("used a recovery time shorter than creating the clone: %+v", got)
	}
}
