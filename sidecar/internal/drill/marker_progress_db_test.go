package drill

import (
	"strings"
	"testing"
	"time"
)

// Keep the reported recovery point fresh in every case. Use two real catalogs.
// Multiple drills share the history fixture, so scheduler_test.go exercises concurrency.
func TestRecoveryEvidenceStoppedProducer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		produced time.Duration
		restored time.Duration
		empty    bool
		want     bool
	}{
		{"missing", 30 * time.Hour, 48 * time.Hour, false, false},
		{"at_cutoff", 26 * time.Hour, 48 * time.Hour, false, false},
		{"inside_window", 26*time.Hour - time.Microsecond, 48 * time.Hour, false, true},
		{"quiet", 48 * time.Hour, 48 * time.Hour, false, true},
		{"fresh", 32 * time.Hour, 2 * time.Hour, false, true},
		{"empty", 30 * time.Hour, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, fixtureSQL, true, tc.restored)
			mustExec(t, r.source, `INSERT INTO sage.snapshots(collected_at) VALUES ($1)`,
				r.recoveryPoint.Add(-tc.produced))
			if tc.empty {
				mustExec(t, r.clone, "DELETE FROM sage.snapshots")
			}
			d := r.drill(t, "producer-"+tc.name)
			d.Now = func() time.Time { return r.recoveryPoint }
			res, err := d.Run(t.Context())
			if err != nil || res.Passed != tc.want || onlyRow(t, r.control).passed != tc.want {
				t.Fatalf("pass %v want %v, err=%v", res.Passed, tc.want, err)
			}
			if !tc.want && (!strings.Contains(res.Failure, "marker") ||
				!strings.Contains(res.Failure, "backup") || res.RecoverySummary != "") {
				t.Fatalf("did not explain missing backup progress: %q", res.Failure)
			}
		})
	}
}

func TestRecoveryEvidencePointPrecision(t *testing.T) {
	r := newRig(t, fixtureSQL, true, -250*time.Millisecond)
	d := r.drill(t, "point-fraction")
	d.Now = func() time.Time { return r.recoveryPoint.Add(time.Second) }
	res, err := d.Run(t.Context())
	if err != nil || !res.Passed || res.RPOSeconds == nil || *res.RPOSeconds != 0 ||
		!strings.Contains(res.RecoverySummary, "marker") || !onlyRow(t, r.control).passed {
		t.Fatalf("lost whole-second precision, passed=%v err=%v", res.Passed, err)
	}
}

func TestRecoveryEvidenceMarkerReadError(t *testing.T) {
	r := newRig(t, fixtureSQL, true, time.Minute)
	mustExec(t, r.source, "ALTER TABLE sage.snapshots RENAME collected_at TO archived_at")
	res, err := r.drill(t, "source-marker").Run(t.Context())
	if err == nil || res.Passed || !strings.Contains(err.Error(), "marker") ||
		onlyRow(t, r.control).passed {
		t.Fatalf("missing source marker field, pass=%v, error=%v", res.Passed, err)
	}
	if made, destroyed := r.adapter.counts(); made != 0 || destroyed != 0 {
		t.Fatalf("started despite unreadable marker, made=%d destroyed=%d", made, destroyed)
	}
}
