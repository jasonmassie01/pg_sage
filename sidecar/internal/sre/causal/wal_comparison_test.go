package causal

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// The existing probe fixtures provide decoded observations. These calculations
// are stateless. No server or concurrent writer is used.
func TestWAL_InvalidByteSamples(t *testing.T) {
	t.Parallel()
	for _, bad := range []float64{math.Inf(1), math.Inf(-1), math.NaN(), -1} {
		for _, i := range []int{1, 4} {
			obs := walCase(nil, nil, 100*mib, archiveOK, archiveOK)
			obs[i].Result.Rows[0]["wal_bytes"] = bad
			d := DiagnoseWAL(obs)
			h := requireStatus(t, d, WriteSurge, StatusAlternative)
			if h.Confidence != 0 || len(h.Contradict)+len(d.Observed) != 0 ||
				(!hasMissing(d, probes.WALCheckpoint, "wal_bytes_unknown") &&
					!hasMissing(d, probes.WALCheckpoint, "counter_reset")) {
				t.Errorf("counter %v at %d produced a rate: %+v", bad, i, d.Observed)
			}
		}
	}
}

func TestWAL_SameBurstThresholds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rate, avg, want float64
		calm            bool
	}{
		{4*mib - 1, math.NaN(), 0, true}, {4 * mib, math.NaN(), 0.5, false},
		{6*mib - 1, 4 * mib, 0, true}, {6 * mib, 4 * mib, 0, false},
		{12*mib - 1, 4 * mib, 0, false}, {12 * mib, 4 * mib, 0.5, false},
		{40*mib - 1, 4 * mib, 0.5, false}, {40 * mib, 4 * mib, 0.7, false},
	} {
		rate := walRate{known: true, ev: "sample", rate: tc.rate, avg: tc.avg, span: 4}
		wal := scoreWriteSurge(rate)
		repl := scoreReplSurge(replWindow{rate: rate})
		for _, h := range []Hypothesis{wal, repl} {
			if h.Confidence != tc.want || (len(h.Contradict) > 0) != tc.calm {
				t.Errorf("rate %v avg %v unexpected evidence: %+v", tc.rate, tc.avg, h)
			}
			if tc.want == 0 || math.IsNaN(tc.avg) {
				continue
			}
			if len(h.Support) == 0 || h.Support[0].EvidenceID != "sample" ||
				strings.Contains(h.Support[0].Text, "since the statistics reset") != (h.Node == WriteSurge) {
				t.Errorf("evidence wording lost: %+v", h.Support)
			}
		}
	}
}

func TestWAL_SeriesRetainsOrderAndMissingEvidence(t *testing.T) {
	t.Parallel()
	id := probes.WALCheckpoint
	errObs := Observation{Result: probes.Result{
		ProbeID: id, Status: probes.StatusError, Reason: "timeout",
	}}
	late := t0.Add(time.Second)
	obs := []Observation{walObs("b", late, 17, walReset), errObs, walObs("a", t0, 1, walReset),
		errObs, walObs("c", late, 18, walReset)}
	w, missing := walSeries(obs, id)
	all, gaps := usableSeries(obs, id)
	if w.n != 3 || w.first.EvidenceID != "a" || w.last.EvidenceID != "c" ||
		len(all) != 3 || all[1].EvidenceID != "b" || len(missing) != 2 ||
		len(gaps) != 1 || gaps[0].Reason != "timeout" || obs[0].EvidenceID != "b" {
		t.Errorf("unexpected order or evidence: %+v, %+v, %+v", w, missing, gaps)
	}
}

// A missing clock is not an observation centuries before the next sample.
func TestWAL_MissingAndOverflowingIntervals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		start, end time.Time
		count      float64
		reason     string
	}{
		{time.Time{}, t0, 2, "samples_out_of_order"},
		{t0, time.Time{}, 2, "samples_out_of_order"},
		{t0, t0, 2, "samples_out_of_order"},
		{t0, t0.Add(time.Nanosecond), math.MaxFloat64, "wal_bytes_unknown"},
	} {
		w := walEvidence{n: 2, first: walObs("a", tc.start, 1, walReset),
			last: walObs("b", tc.end, tc.count, walReset)}
		rate, gaps := measureRate(w, false)
		if rate.known || len(gaps) != 1 || gaps[0].Reason != tc.reason ||
			gaps[0].ProbeID != probes.WALCheckpoint {
			t.Errorf("got %+v with %+v, want missing %s", rate, gaps, tc.reason)
		}
	}
}
