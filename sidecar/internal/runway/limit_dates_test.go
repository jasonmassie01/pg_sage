package runway

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Parallel subtests reuse immutable inputs. The real server clock and probe
// projection boundary are checked separately on PostgreSQL 14 through 19.
func TestLimitDatesSequence(t *testing.T) {
	s := probes.SequenceRunway{Sequence: "public.ticket_seq", LastValue: 32567,
		Increment: 1, Limit: 32767, MaxValue: 2147483647, TypeMax: 2147483647,
		OwnerTypeMax: 32767, OwnerColumn: "public.tickets.id", OwnerType: "smallint"}
	tr := trend(probes.RunwaySequence, s.Sequence, 15, 14*24*time.Hour, 32567,
		32767, 100.0/86400, 1)
	tr.LastAt = time.Date(2028, 2, 27, 23, 30, 0, 0, time.FixedZone("west", -21600))
	tr.FirstAt = tr.LastAt.AddDate(0, 0, -14)
	for _, c := range []struct {
		name   string
		change func(*probes.SequenceRunway)
		want   []string
	}{
		{"column", func(*probes.SequenceRunway) {}, []string{s.OwnerColumn, "widen"}},
		{"bound", func(x *probes.SequenceRunway) {
			x.MaxValue, x.OwnerTypeMax = 32767, 2147483647
		}, []string{"MAXVALUE", "column"}},
		{"counter", func(x *probes.SequenceRunway) {
			x.MaxValue, x.TypeMax = 32767, 32767
		}, []string{"sequence", "column"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sq := s
			c.change(&sq)
			r := dateRunway(t, tr, sq)
			checkLimit(t, r, "2028-03-01T05:30:00Z", append(c.want, "100", "day")...)
			if r.Detail["rate_per_s"] != tr.RatePerS || r.SecondsToLimit != 172800 {
				t.Errorf("100/day, two days to limit, got %v", r.Detail)
			}
		})
	}
}

func dateRunway(t *testing.T, tr probes.RunwayTrend, s probes.SequenceRunway) Runway {
	t.Helper()
	rs, _ := Evaluate(EvalInput{TrendsOK: true, Trends: []probes.RunwayTrend{tr},
		SequencesOK: true, Sequences: []probes.SequenceRunway{s}}, testOptions())
	if len(rs) != 1 {
		t.Fatalf("want one forecast for %q, got %d", tr.Subject, len(rs))
	}
	return rs[0]
}

func checkLimit(t *testing.T, r Runway, at string, words ...string) {
	t.Helper()
	f := r.Finding()
	if f.Detail["projected_limit_at"] != at || !strings.Contains(f.Recommendation, at) ||
		f.RecommendedSQL != "" {
		t.Errorf("want advice dated %s, got %q, date %v", at, f.Recommendation,
			f.Detail["projected_limit_at"])
	}
	for _, w := range words {
		if !strings.Contains(strings.ToLower(f.Recommendation), strings.ToLower(w)) {
			t.Errorf("missing %q in %q", w, f.Recommendation)
		}
	}
}

func TestLimitDatesDescending(t *testing.T) {
	s := probes.SequenceRunway{Sequence: "public.down", Increment: -2, LastValue: -800,
		MinValue: -1000, Limit: -1000, TypeMin: -32768, OwnerTypeMin: -2147483648}
	tr := trend(probes.RunwaySequence, s.Sequence, 15, 24*time.Hour, 800, 1000, 4, 1)
	r := dateRunway(t, tr, s)
	checkLimit(t, r, "2026-10-01T12:00:50Z", "falls", "MINVALUE")
	if r.Detail["limit"] != -1000.0 || r.Detail["last_value"] != -800.0 {
		t.Errorf("reversed bounds %v", r.Detail)
	}
	s.MinValue, s.Limit = -1200, -1200
	r = dateRunway(t, tr, s)
	if strings.Contains(r.Recommendation, "MINVALUE") {
		t.Errorf("stale trend attributed to a different current limit: %s", r.Recommendation)
	}
}

func TestLimitDatesWraparound(t *testing.T) {
	for _, c := range []struct {
		kind         string
		net          float64
		date, phrase string
		x            *probes.XIDRunway
	}{
		{probes.RunwayXID, 20, "2026-10-01T12:05:00Z", "XID", xidReading(2107477647, 2e8)},
		{probes.RunwayMXID, -8, "2026-10-01T12:01:00Z", "if", mxidReading(2107477647, 4e8)},
	} {
		tr := ageTrend(c.kind, WraparoundWarnAge-6000, 100, c.net)
		rs, _, _ := evalAge(c.x, tr, testOptions())
		if len(rs) != 1 {
			t.Fatalf("missing %s warning", c.kind)
		}
		checkLimit(t, rs[0], c.date, c.phrase, "warning", "vacuum", "oldest")
	}
}

func TestLimitDatesCapacity(t *testing.T) {
	for _, c := range []struct{ kind, next string }{
		{probes.RunwayDiskUsed, "capacity"}, {probes.RunwayWALSlot, "consumer"},
	} {
		tr := trend(c.kind, "peer", 12, time.Hour, 1000, 7000, 10, 1)
		r := dateRunway(t, tr, probes.SequenceRunway{})
		checkLimit(t, r, "2026-10-01T12:10:00Z", c.next, "bytes")
	}
}

func TestLimitDatesMemberThresholds(t *testing.T) {
	e := MXMemberEstimate{MXControl: MXControl{CheckpointAt: evalAt}, Members: 840,
		StdErr: 20, Live: 210, Sampled: 100, Status: MXMeasured}
	l := mxLimits{safe: 1000, hard: 2000}
	f := mxFinding(e, mxRunway(e, 2, true, l), l, clusterScope{})
	for k, v := range map[string]string{"projected_limit_at": "2026-10-01T12:01:00Z",
		"projected_hard_limit_at": "2026-10-01T12:09:20Z"} {
		if f.Detail[k] != v || !strings.Contains(f.Recommendation, v) {
			t.Errorf("checkpoint plus time to %s = %v, words %s", k, f.Detail[k], f.Recommendation)
		}
	}
	e.Members = 1100
	f = mxFinding(e, mxRunway(e, 0, false, l), l, clusterScope{})
	if f.Detail["projected_limit_at"] != nil || f.Detail["projected_hard_limit_at"] != nil ||
		!strings.Contains(f.Recommendation, "unknown") {
		t.Errorf("must not invent past or unknown dates: %v", f)
	}
}

func TestLimitDatesEdge(t *testing.T) {
	tr := trend(probes.RunwaySequence, "seq", 15, time.Hour, 100, 200, 2, 1)
	for _, rate := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		tr.RatePerS = rate
		if rs := evalOne(t, tr); len(rs) != 0 {
			t.Errorf("rate %g cannot project a limit, got %+v", rate, rs)
		}
	}
	tr.RatePerS, tr.LastValue = 2, 200
	r := dateRunway(t, tr, probes.SequenceRunway{})
	if r.Detail["projected_limit_at"] != nil || !strings.Contains(r.Recommendation, "reached") {
		t.Errorf("already at limit: %s", r.Recommendation)
	}
	tr.LastAt = time.Time{}
	if rs := evalOne(t, tr); len(rs) != 0 {
		t.Errorf("missing clock gave %v", rs)
	}
}

func TestLimitDatesAgeVersion(t *testing.T) {
	for v, limit := range map[int64]float64{180005: 2107483647, 190000: 2047483647} {
		r := probes.Result{ProbeID: probes.XIDRunwayProbe, Status: probes.StatusOK,
			Rows: []probes.Row{{"server_version_num": v, "next_xid": 1e8, "mxid_counter": 5e6,
				"cluster_xid_age": 2e5, "cluster_mxid_age": 7e4}}}
		x, err := probes.XIDRunwayOf(r)
		if err != nil {
			t.Fatalf("version %d: %v", v, err)
		}
		ss := BuildSamples(Snapshot{XID: &x}, testOptions())
		if len(ss) != 2 || ss[0].Limit != limit || ss[1].Limit != limit {
			t.Errorf("version %d want warning age %.0f on both series, got %v", v, limit, ss)
		}
	}
}
