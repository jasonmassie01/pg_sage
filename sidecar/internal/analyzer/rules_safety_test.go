package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Pure observations. No shared mutable state or external commands.
func TestDurabilityAndCleanup(t *testing.T) {
	s := &collector.Snapshot{}
	if safetyKnown(s, nil) || len(ruleSafety(s, nil, nil, nil)) != 0 {
		t.Error("no settings cannot prove danger or safety")
	}
	n := int64(1)
	settings := &collector.SafetySettings{ChecksumFailures: &n}
	s.System.Safety = settings
	got := ruleSafety(s, nil, nil, nil)
	if len(got) != 4 || got[0].Severity != "critical" || got[1].Severity != "warning" ||
		got[2].Category != "damaged_data" || got[3].ObjectType != "database" {
		t.Fatalf("server outcomes %+v", got)
	}
	settings.Fsync, settings.FullPageWrites, settings.Cleanup = true, true, true
	settings.ChecksumFailures = nil
	s.Tables = []collector.TableStats{{RelName: "t", NLiveTup: 9999,
		Reloptions: []string{"autovacuum_enabled=false"}}}
	if got = ruleSafety(s, nil, nil, nil); len(got) != 0 {
		t.Fatal("small table flagged")
	}
	s.Tables[0].RelTuples = 10000
	if got = ruleSafety(s, nil, nil, nil); len(got) != 1 ||
		got[0].Category != "cleanup_switched_off" || got[0].RecommendedSQL != "" {
		t.Errorf("off table needs review: %v", got)
	}
}
