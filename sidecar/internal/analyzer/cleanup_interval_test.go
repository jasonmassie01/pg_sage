package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// No mutable state. The two snapshots describe one complete interval.
func TestMeasuredCleanupTrigger(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	settings := &collector.SafetySettings{Cleanup: true, VacuumScale: 0.20,
		VacuumCap: -1, VacuumThreshold: 50}
	tab := collector.TableStats{RelID: 1, SchemaName: "app", RelName: "t",
		NLiveTup: 1200000, NTupUpd: 3000000}
	before := &collector.Snapshot{CollectedAt: at, Tables: []collector.TableStats{tab}}
	cur := &collector.Snapshot{CollectedAt: at.Add(24 * time.Hour), Tables: []collector.TableStats{tab}}
	before.System.RelationStatsEpoch = at
	cur.System.RelationStatsEpoch = at
	cur.System.Safety = settings
	check := func(want bool) {
		t.Helper()
		got := ruleAutovacuumTuning(cur, before, &config.Config{}, nil)
		if (len(got) == 1) != want {
			t.Fatalf("cleanup %v, want %t", got, want)
		}
		if want && (got[0].Detail["effective_source"] != "server" ||
			got[0].Detail["recommended_scale_factor"] != 0.05) {
			t.Fatal(got[0])
		}
	}
	check(false)
	cur.Tables[0].NDeadTup = 20000
	check(true)
	settings.VacuumScale = 0.01
	check(false)
	settings.VacuumScale = 0.2
	settings.VacuumCap = 60000
	check(false)
	settings.VacuumCap = -1
	cur.System.RelationStatsEpoch = cur.CollectedAt
	check(false)
}
