package analyzer

import "testing"

// Verify the same PostgreSQL history and retry behavior as the other daily
// upgrade identities, without assuming a live major or inventing a target.
func TestPG19DailyScopeRetirement(t *testing.T) {
	h := newInventoryHistory(t)
	q := h.a.pool
	d := &deferredUpgrade{}
	const version = "SELECT current_setting('server_version_num')::int/10000"
	if err := q.QueryRow(t.Context(), version).Scan(&d.source); err != nil {
		t.Fatal(err)
	}
	live := d.source // DetectUpgrade consumes the one daily observation.
	old := objectIssue(14, 19, "cluster_settings")
	keep := objectIssue(14, 18, "cluster_settings")
	if err := UpsertFindings(t.Context(), q, []Finding{old, keep}); err != nil {
		t.Fatal(err)
	}
	h.a.WithSupplementalDetector(d)
	if err := deferredCycle(t, h, 1); err != nil {
		t.Fatal(err)
	}
	verifyRetry(t, h, live, old.ObjectIdentifier)
	if countFindingRows(t, q, upgradeCategory, keep.ObjectIdentifier, "open") != 1 {
		t.Fatal("closed a setting for another target")
	}
}
