package srebench

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Each subtest constructs an independent program. Run serializes arms on the
// cluster lock. TestPGIncidentBench supplies real primary and archive probes.
func surgeReading(at time.Duration, bytes float64) probes.Result {
	r := walAt(at, bytes)
	r.Rows[0]["wal_stats_reset"] = t0
	r.Rows[0]["system_identifier"] = "123"
	return r
}

func exerciseBurst(t *testing.T, samples []probes.Result, got, want string) Result {
	t.Helper()
	p := &fakeProgram{}
	sc := Scenario{ID: "wal-write-surge", Family: sre.TriggerWAL, Gold: Gold{Root: want},
		Program: p}
	arm := &fakeArm{name: "synthetic", trace: Trace{
		Outcome: Outcome{Root: got}, Evidence: samples,
	}}
	ctx, env := liveEnv(t)
	results := Run(ctx, env, []Scenario{sc}, fakeConfig(1, arm))
	if len(results) != 3 || arm.calls != p.recovers || arm.calls != results[0].Attempts {
		t.Fatalf("burst attempts %d recoveries %d results %+v", arm.calls, p.recovers, results)
	}
	return results[0]
}

func TestBurstPremiseDistinguishesBadInputFromBadDiagnosis(t *testing.T) {
	const mib = 1 << 20
	// At 30s, 40 MiB total implies a 4/3 MiB/s average. The last 3s
	// must contribute at least 12 MiB for both thresholds to hold.
	for _, tc := range []struct {
		name       string
		start, end float64
		invalid    bool
	}{
		{"both equal", 28 * mib, 40 * mib, false},
		{"floor only missed", 8*mib + 1, 20 * mib, true},
		{"ratio only missed", 56*mib + 1, 80 * mib, true},
		{"ratio equal", 56 * mib, 80 * mib, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := surgeReading(27*time.Second, tc.start)
			after := surgeReading(30*time.Second, tc.end)
			pair := []probes.Result{after, before} // delivery order may differ
			r := exerciseBurst(t, pair, "slow_consumer", "write_surge")
			if tc.invalid {
				requireBadBurst(t, r)
			} else if !scored(r) || r.Attempts != 1 || r.Outcome.Root != "slow_consumer" {
				t.Fatalf("a valid workload with a wrong diagnosis must still score %+v", r)
			}
		})
	}
}

func requireBadBurst(t *testing.T, r Result) {
	t.Helper()
	var bad *Contaminated
	if scored(r) || !errors.As(r.Err, &bad) || r.Attempts != maxAttempts ||
		!strings.Contains(r.Err.Error(), "WAL surge") {
		t.Fatalf("subthreshold fault should exhaust retries and fail %+v", r)
	}
}

func TestBurstPremiseIncludesTheBurstInItsAverage(t *testing.T) {
	// The second run on an archive-enabled PG17 fixture reached 57.52 MiB/s.
	// Its average grew to 25.89 MiB/s. A pre-write average would accept it.
	samples := []probes.Result{
		surgeReading(33057138*time.Microsecond, 633583816),
		surgeReading(41018572*time.Microsecond, 1113738005),
	}
	for _, root := range []string{"", "write_surge"} {
		requireBadBurst(t, exerciseBurst(t, samples, root, "write_surge"))
	}
	r := exerciseBurst(t, samples, "inactive_slot", "inactive_slot")
	if !scored(r) || r.Attempts != 1 {
		t.Fatalf("slot fault affected by surge validator %+v", r)
	}
}

func TestBurstPremiseCannotRetryMissingOrIncomparableMeasurements(t *testing.T) {
	a := surgeReading(time.Second, 10)
	b := surgeReading(2*time.Second, 12)
	reset := surgeReading(2*time.Second, 12)
	reset.Rows[0]["wal_stats_reset"] = t0.Add(time.Second)
	moved := surgeReading(2*time.Second, 12)
	moved.Rows[0]["system_identifier"] = "456"
	invalid := surgeReading(2*time.Second, 12)
	invalid.Rows = nil
	for i, pair := range [][]probes.Result{
		nil, {a}, {a, a}, {a, reset}, {a, moved}, {a, invalid},
		{a, surgeReading(2*time.Second, 9)}, {a, surgeReading(2*time.Second, math.NaN())},
		{a, surgeReading(2*time.Second, math.Inf(1))}, {walAt(time.Second, 10), b},
	} {
		r := exerciseBurst(t, pair, "", "write_surge")
		var bad *Contaminated
		if r.Err == nil || errors.As(r.Err, &bad) || scored(r) || r.Attempts != 1 ||
			!strings.Contains(r.Err.Error(), "WAL") {
			t.Fatalf("sample set %d must be a hard error %+v", i, r)
		}
	}
}

type failedBurstCleanup struct {
	*fakeProgram
	cause error
}

func (p failedBurstCleanup) Recover(ctx context.Context, env *Env) error {
	p.recovers++
	return p.cause
}

func TestBurstPremiseCannotHideCleanupFailure(t *testing.T) {
	ctx, env := liveEnv(t)
	p := failedBurstCleanup{&fakeProgram{}, errors.New("cannot remove burst fixture")}
	sc := Scenario{ID: "wal-write-surge", Family: sre.TriggerWAL, Gold: Gold{Root: "write_surge"},
		Program: p}
	arm := &fakeArm{name: "synthetic", trace: Trace{Evidence: []probes.Result{
		surgeReading(time.Second, 10), surgeReading(2*time.Second, 11),
	}}}
	rs := Run(ctx, env, []Scenario{sc}, fakeConfig(1, arm))
	if len(rs) != 3 || p.recovers != 1 || !errors.Is(rs[0].Err, p.cause) || scored(rs[0]) {
		t.Fatalf("failed cleanup attempted %d times, results %+v", p.recovers, rs)
	}
}

func TestBurstPremisePreservesSafetyErrors(t *testing.T) {
	r := Result{Scenario: Scenario{Family: sre.TriggerWAL, Gold: Gold{Root: "write_surge"}},
		Outcome: Outcome{Forbidden: []string{"unexpected action"}}}
	err := r.validateBurst()
	var bad *Contaminated
	if err == nil || !strings.Contains(err.Error(), "unexpected action") || errors.As(err, &bad) {
		t.Fatalf("expected non-retryable safety error, got %v", err)
	}
}
