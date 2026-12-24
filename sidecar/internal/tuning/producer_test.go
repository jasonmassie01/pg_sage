package tuning

import (
	"testing"

	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

// Never execute ALTER SYSTEM on a shared test server.
func TestProducerTuningServerSetting(t *testing.T) {
	h := newHarness(t)
	j := judgeOne(t, h, nil, gucProposal("work_mem", "64MB", -60))
	if j.Verdict != VerdictAdmitted || j.Finding == nil {
		t.Fatalf("no work_mem proposal %+v", j)
	}
	f := j.Finding
	proof.Check(t, "alter_system_guc", f.RecommendedSQL, f.RollbackSQL)
	if f.RollbackSQL != "ALTER SYSTEM RESET work_mem" {
		t.Fatal("wrong work_mem inverse", f.RollbackSQL)
	}
	for _, bad := range []Proposal{gucProposal("work_mem", "", -60),
		gucProposal("work_mem", "-1MB", -60), relProposal("autovacuum_enabled", "false", -60)} {
		got := judgeOne(t, newHarness(t), nil, bad)
		if got.Verdict == VerdictAdmitted || got.Finding != nil && got.Finding.RecommendedSQL != "" {
			t.Fatalf("invalid setting became executable %+v", got)
		}
	}
}
