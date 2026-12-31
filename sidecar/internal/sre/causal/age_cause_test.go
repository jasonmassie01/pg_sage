package causal

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// The earlier relation in the combined ranking is the MultiXact case.
// These pure observations exercise the decoder and diagnosis without shared state.
func agePair() ([]Observation, probes.Row, probes.Row) {
	at := time.Date(2026, 12, 30, 17, 0, 0, 0, time.FixedZone("west", -5*3600))
	in := wrapCase(overdue, wholder{kind: probes.HolderSession, pid: 7, age: 19e6})
	in[1] = obs("E2", probes.WraparoundTablesProbe,
		probes.Row{"relation": "public.parts", "xid_age": 20e6, "mxid_age": 2105323647.0,
			"freeze_max_age": 2e8, "mxid_freeze_max_age": 4e8, "autovacuum_enabled": true},
		probes.Row{"relation": "public.orders", "xid_age": 160e6, "mxid_age": 1.0,
			"freeze_max_age": 2e8, "mxid_freeze_max_age": 4e8, "autovacuum_enabled": true})
	x := trendRow(probes.RunwayXID, probes.SubjectCluster, 61, 206683647, 2107483647, 2000, 1)
	m := trendRow(probes.RunwayMXID, probes.SubjectCluster, 61, 2105323647, 2107483647, 200, 1)
	x["value_rate_per_s"], m["value_rate_per_s"] = 1000.0, 100.0
	for _, row := range []probes.Row{x, m} {
		row["first_at"], row["last_at"] = at.Add(-time.Hour), at
	}
	in[4] = trendsObs("E5", x, m)
	in[5] = xidSample("E6", t0.Add(5*time.Second), 1e6+15000, 1, 3, true)
	return in, x, m
}

func TestWraparound_MatchingTableAndClock(t *testing.T) {
	in, _, _ := agePair()
	for _, subject := range []string{"table public.parts", "mxid"} {
		d := DiagnoseWraparound(in, subject)
		if !hasObserved(d, "E2", "public.parts", "multixact", "2105323647") ||
			!hasObserved(d, "E5", "multixact", "2026-12-31T04:00:00Z", "net") {
			t.Errorf("%s missed six-hour net projection: %+v", subject, d.Observed)
		}
		if d.Root != nil || d.Conclusive {
			t.Errorf("%s blamed an XID mechanism: %+v", subject, d.Root)
		}
		for _, id := range []NodeID{XminHeldBySession, XIDConsumptionSurge} {
			if h, _ := byNode(d, id); len(h.Support)+len(h.Contradict) != 0 {
				t.Errorf("%s used unrelated XID evidence: %+v", subject, h)
			}
		}
	}
}

func TestWraparound_XIDUsesItsOwnTableAndConsumption(t *testing.T) {
	in, _, _ := agePair()
	d := DiagnoseWraparound(in, "xid")
	if !hasObserved(d, "E2", "public.orders", "XID", "160000000") ||
		!hasObserved(d, "E5", "XID", "2027-01-21T22:00:00Z") {
		t.Errorf("want the XID table and 22-day net projection, got %+v", d.Observed)
	}
	// 3000/s is calm relative to 2000 consumed/s, triple the net age rate.
	requireStatus(t, d, XIDConsumptionSurge, StatusRuledOut)
}

func TestWraparound_MissingMultiXactTrend(t *testing.T) {
	in, x, _ := agePair()
	in[4] = trendsObs("E5", x)
	d := DiagnoseWraparound(in, "table public.parts")
	if !hasMissing(d, probes.RunwayTrendsProbe, "mxid_trend_unavailable") ||
		hasObserved(d, "E5") || d.Root != nil {
		t.Fatalf("an unrelated XID trend cannot fill a gap: %+v", d)
	}
}

func TestWraparound_ConditionalConsumption(t *testing.T) {
	in, _, m := agePair()
	for _, slope := range []float64{0, -3} {
		m["value_rate_per_s"] = slope
		in[4] = trendsObs("E5", m)
		d := DiagnoseWraparound(in, "mxid")
		if !hasObserved(d, "E5", "2026-12-31T01:00:00Z", "if", "freez") {
			t.Errorf("age slope %v needs a conditional three-hour projection: %+v", slope, d.Observed)
		}
	}
	m["last_value"] = m["last_limit"]
	in[4] = trendsObs("E5", m)
	d := DiagnoseWraparound(in, "mxid")
	if !hasObserved(d, "E5", "reached") || hasObserved(d, "E5", "2026-12-30T22:00:00Z") {
		t.Fatalf("already at the limit, got %+v", d.Observed)
	}
}
