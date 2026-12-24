package autovacuum

import (
	"strings"
	"testing"
)

// The generator works only on its sealed input. Subtests run in parallel on
// independent packs. Live measurements are tested in the coordinator.
func TestVacuumEstimateScope(t *testing.T) {
	for _, tc := range []struct {
		name string
		days []int64
		note string
	}{
		{"gap", []int64{100000, -1, 900000}, "consecutive"},
		{"stale", []int64{900000, 1000000, -1}, "consecutive"},
		{"negative", []int64{700000, -2, 900000}, "negative"},
		{"declining", []int64{1900000, 900000, 50000}, "rise"},
		{"flat", []int64{900000, 900000}, "rise"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := orders()
			f.DeadTuples = series(tc.days...)
			if tc.name == "negative" {
				f.DeadTuples[1] = &tc.days[1]
			}
			cs, cov := generate(t, packOf(t, stockSettings(), f))
			if len(cs) != 0 || !strings.Contains(strings.Join(cov.Notes, " "), tc.note) {
				t.Fatalf("unexpected forecast or silent omission: %+v notes=%v", cs, cov.Notes)
			}
		})
	}
}

func TestVacuumForecastExplainsAssumptions(t *testing.T) {
	f := orders()
	f.DeadTuples = series(9900000, -1, 100000, 700000, 1300000)
	cs, _ := generate(t, packOf(t, stockSettings(), f))
	if len(cs) != 1 {
		t.Fatalf("recent continuous series: %+v", cs)
	}
	c := cs[0]
	q := c.Prediction.Quantities
	if q["dead_tuple_peak"] != 1300000 || q["growth_per_hour"] != 25000 ||
		q["positive_intervals"] != 2 || q["observed_days"] != 3 {
		t.Fatalf("forecast crossed the gap: %v", q)
	}
	for _, part := range []string{"estimated", "median positive daily", "25000", "1.017", "495467",
		"vacuum duration", "worker"} {
		if !strings.Contains(c.Reason, part) {
			t.Errorf("missing %q in %q", part, c.Reason)
		}
	}
	if strings.Contains(c.Reason, "new dead tuples") {
		t.Errorf("gross churn claimed: %s", c.Reason)
	}
	f.Reloptions = map[string]string{"autovacuum_vacuum_scale_factor": "0.01"}
	cs, _ = generate(t, packOf(t, stockSettings(), f))
	if len(cs) != 1 || cs[0].ForwardSQL != "" ||
		!strings.Contains(cs[0].Reason, "may be falling behind") {
		t.Fatalf("unproven cause must remain advice: %+v", cs)
	}
}
