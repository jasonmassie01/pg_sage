package optimizer

import (
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

func impactParent(minute int, withB bool) *collector.Snapshot {
	s := impactSnap(time.Duration(minute) * time.Minute)
	s.Indexes = nil
	s.Tables = []collector.TableStats{
		{SchemaName: "app", RelName: "p", RelID: 70, Relkind: "p"},
		{SchemaName: "app", RelName: "a", RelID: 71, NLiveTup: 100,
			NTupIns: int64(minute / 30 * 5000)},
		{SchemaName: "app", RelName: "b", RelID: 72, NLiveTup: 50},
	}
	s.Partitions = []collector.PartitionInfo{
		{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "a"},
	}
	if withB {
		s.Partitions = append(s.Partitions, collector.PartitionInfo{
			ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "b"})
	}
	return s
}

// Existing observations of a leaf before it joined this parent cannot
// supply reads or writes for the parent. This applies in either direction.
func TestImpactIntervalMembershipChanges(t *testing.T) {
	for _, change := range []string{"attach", "detach", "new parent", "unknown map"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			first := impactParent(0, change != "attach")
			second := impactParent(60, change != "detach")
			third := impactParent(120, change != "detach")
			for _, s := range []*collector.Snapshot{second, third} {
				s.Tables[2].SeqScan, s.Tables[2].SeqTupRead = 1, 100000
				if change == "new parent" {
					s.Tables[0].RelID = 77
				}
			}
			if change == "unknown map" {
				first.Unavailable = map[string]string{"partitions": "read timed out"}
			}
			first.ObserveRelations(nil)
			second.ObserveRelations(first)
			requireImpactHold(t, impactContext(second))
			third.ObserveRelations(second)
			tc := impactContext(third)
			if !tc.WriteRateKnown || tc.WriteRate != 100 || tc.inserts != 10000 ||
				math.Abs(impactPrice(tc)-12000) > 1e-7 {
				t.Errorf("expected only the common hour with 10,000 inserts: %+v", tc)
			}
		})
	}
}

// The first complete hour after a change is minute 30 through 90. If
// leaves rotate independently, a 30-minute phase offset can persist forever.
func TestImpactIntervalOffPhaseConverges(t *testing.T) {
	for _, event := range []string{"new leaf", "leaf counter reset"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			var prev *collector.Snapshot
			for minute := 0; minute <= 180; minute += 30 {
				cur := impactParent(minute, true)
				if minute == 0 {
					if event == "new leaf" {
						cur.Tables, cur.Partitions = cur.Tables[:2], cur.Partitions[:1]
					} else {
						cur.Tables[2].NTupIns = 1000
					}
				}
				cur.ObserveRelations(prev)
				prev = cur
				tc := impactContext(cur)
				if minute < 90 {
					requireImpactHold(t, tc)
					continue
				}
				if !tc.WriteRateKnown || tc.WriteRate != 100 || tc.LiveTuples != 150 ||
					math.Abs(impactPrice(tc)-12000) > 1e-7 {
					t.Errorf("minute %d lost common activity: rate %v rows %d price %v",
						minute, tc.WriteRate, tc.LiveTuples, impactPrice(tc))
				}
			}
		})
	}
}

// Statement call totals can predate every HOT update in this hour. The
// measured number of updates stays fixed as the unrelated old calls vary.
func TestImpactIntervalHOTExposure(t *testing.T) {
	for _, tt := range []struct {
		method string
		major  int
		want   float64
	}{
		{"btree", 19, 24000},
		{"brin", 15, 24000},
		{"brin", 16, 0},
		{"brin", 19, 0},
	} {
		for _, calls := range []int64{0, 990000} {
			tc := TableContext{
				PGMajor: tt.major, IndexCount: 1, writeDays: 1.0 / 24, updates: 10000, hot: 10000,
				ColumnsKnown: true, Columns: []ColumnInfo{{Name: "status"}, {Name: "note"}},
				Queries: []QueryInfo{
					{Text: "UPDATE t SET note=$1 WHERE id=$2", Calls: calls},
					{Text: "UPDATE t SET status=$1 WHERE id=$2", Calls: 10000},
				},
			}
			spec := IndexSpec{Method: tt.method}
			got := tc.writePrice([]string{"status"}, spec, plannerCosts{})
			if math.Abs(got-tt.want) > 1e-7 {
				t.Errorf("PG%d %s with %d old calls: got %.3f, want %.3f",
					tt.major, tt.method, calls, got, tt.want)
			}
		}
	}
}
