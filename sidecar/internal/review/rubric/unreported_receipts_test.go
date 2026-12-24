package rubric

import "testing"

// evidence-analysis-04: with no receipt the reason must not claim that
// the producer reported a state; a reported state is still quoted.
func TestFindingResultUnreportedCoverageReason(t *testing.T) {
	got := findingResult(FindingsInput{Receipts: map[string]string{}}, "backup_stale")
	want := "cloud_telemetry has not reported coverage of backup_stale for this database"
	if got.Status != StatusUnknown || got.Reason != want {
		t.Fatalf("no receipt: %+v, want reason %q", got, want)
	}
	got = findingResult(FindingsInput{Receipts: map[string]string{
		"migration_safety": "failed"}}, "migration_safety")
	if got.Status != StatusUnknown || got.Reason != "migration: migration_safety is failed" {
		t.Fatalf("failed receipt: %+v", got)
	}
}
