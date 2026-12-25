package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// Each sample is local, consumed under the analyzer's cycle lock. No concurrent
// mutation is allowed. These are deterministic unit inputs for production decisions.
func TestEvidenceAfterReset(t *testing.T) {
	at := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	tab := collector.TableStats{SchemaName: "app", RelName: "t", RelID: 4, RelTuples: 20000,
		NLiveTup: 0, NDeadTup: 1500, ModSinceAnalyze: 11000}
	cur := &collector.Snapshot{CollectedAt: at, Tables: []collector.TableStats{tab}}
	cfg := &config.Config{}
	cfg.Analyzer.TableBloatDeadTuplePct = 20
	if got := ruleTableBloat(cur, nil, cfg, nil); len(got) != 0 {
		t.Errorf("7.5%% dead rows proposed VACUUM: %v", got)
	}
	if got := ruleStaleStatisticsAt(cur, cfg, at); len(got) != 0 {
		t.Errorf("absent last_analyze is no proof: %v", got)
	}
	cur.Tables[0].StatsState = "absent"
	cur.Tables[0].ModSinceAnalyze = 0
	got := ruleStaleStatisticsAt(cur, cfg, at)
	if len(got) != 1 || got[0].RecommendedSQL == "" || got[0].Detail["statistics"] != "absent" {
		t.Fatalf("missing ANALYZE: %v", got)
	}
}

func TestDetectionPriority(t *testing.T) {
	got := prioritize([]Finding{
		{Category: "duplicate_index", Severity: "critical", Title: "Same index"},
		{Category: "cache_hit_ratio", Severity: "critical"},
		{Category: "missing_index", Severity: "info", Detail: map[string]any{"saved_ms_per_day": 3601000.0}},
		{Category: "sequence_exhaustion", Severity: "warning", Title: "Counter"},
	})
	if len(got) != 3 || got[0].Severity != "info" || got[0].Detail["urgency"] != "tidy" ||
		got[1].Detail["urgency"] != "plan" || got[1].Detail["horizon"] != "this month" ||
		got[2].Detail["why"] != "Counter" {
		t.Errorf("urgencies %v", got)
	}
}

func TestCheckpointWindowPressure(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		bytesPerRequest int64
		expect          bool
	}{{100, false}, {500, true}} {
		var history checkpointHistory
		for i := 0; i <= 13; i++ {
			s := &collector.Snapshot{CollectedAt: base.Add(time.Duration(i) * 5 * time.Minute)}
			s.System.CheckpointStatsEpoch = base
			s.System.WALStatsEpoch = base
			s.System.CheckpointsRequested = int64(i)
			s.System.WALBytes = int64(i) * tc.bytesPerRequest
			s.System.MaxWALBytes = 1000
			hits, known := history.observe(s)
			if i < 12 && known {
				t.Fatal("premature pressure decision")
			}
			if i == 13 && (!known || (hits > 0) != tc.expect) {
				t.Fatalf("window %v = %d,%v", tc, hits, known)
			}
		}
	}
}

func TestReplicaReceiptInput(t *testing.T) {
	cur := &collector.Snapshot{Replication: &collector.ReplicationStats{}}
	if !hasReplication(cur, nil) {
		t.Fatal("empty read not counted")
	}
	cur.Unavailable = map[string]string{"replication": "slots failed"}
	if hasReplication(cur, nil) {
		t.Fatal("partial read counted as a success")
	}
	cur.Archiver = &collector.ArchiverStats{ArchiveMode: "off"}
	if hasArchiver(cur, nil) {
		t.Fatal("disabled archive counted as a pass")
	}
}

func TestCheckpointPressureNeedsTwoCleanWindowsToClose(t *testing.T) {
	h := checkpointHistory{}
	base := checkpointPoint{}
	for i, tc := range []struct {
		count, wal, want int64
		open             bool
	}{
		{6, 2400, 0, false}, {6, 2400, 6, true}, {8, 1, 8, true}, {2, 1, 2, true}, {2, 1, 0, false},
	} {
		got, _ := h.evaluate(base, checkpointPoint{requests: tc.count, wal: tc.wal, limit: 1000})
		if got != tc.want || h.open != tc.open {
			t.Fatalf("observation %d: pressure %d open %v, want %d %v", i, got, h.open, tc.want, tc.open)
		}
	}
}

// The collection stream can advance many times during one analyzer cycle.
// Neither the stored collector interval nor the published rows may change.
func TestAnalyzerOwnsItsMeasurementWindow(t *testing.T) {
	a := &Analyzer{logFn: noopLog}
	start := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	sample := func(after time.Duration, n int64) *collector.Snapshot {
		return &collector.Snapshot{CollectedAt: start.Add(after), StatsEpoch: start,
			System: collector.SystemStats{RelationStatsEpoch: start, Deadlocks: n,
				Interval: &collector.SystemInterval{Seconds: 60}},
			Tables: []collector.TableStats{{RelName: "orders"}}}
	}
	first := sample(0, 10)
	cur, base := a.analysisWindow(first)
	if cur == nil || base != nil || cur.System.Interval != nil {
		t.Fatalf("first window %v %v", cur, base)
	}
	latest := sample(10*time.Minute, 18)
	cur, base = a.analysisWindow(latest)
	iv := cur.System.Interval
	if base.CollectedAt != start || iv == nil || iv.Seconds != 600 || iv.Deadlocks == nil ||
		*iv.Deadlocks != 8 || latest.System.Interval.Seconds != 60 {
		t.Fatalf("analysis window %v; original %v", iv, latest.System.Interval)
	}
	cur.Tables[0].RelName = "changed"
	if latest.Tables[0].RelName != "orders" {
		t.Fatal("wrote to the shared snapshot")
	}
	if again, _ := a.analysisWindow(latest); again != nil {
		t.Fatal("duplicate was reanalyzed")
	}
	next := sample(20*time.Minute, 19)
	next.StatsEpoch = start.Add(15 * time.Minute)
	cur, base = a.analysisWindow(next)
	if !cur.StatsReset || next.StatsReset || hasQueryInterval(cur, base) {
		t.Fatal("missed reset between analyzer cycles or changed collector snapshot")
	}
}
