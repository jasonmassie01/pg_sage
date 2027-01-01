package analyzer

import (
	"fmt"
	"testing"
)

// Exercise the persisted queue after a retained database changes server
// major. The daily timer's result is supplied. The SQL independently checks
// the actual running server. The shared retirement write has race coverage
// in TestDeferredSourceHistory.
func TestPG19ObjectsDeferredHistory(t *testing.T) {
	h := newInventoryHistory(t)
	q := h.a.pool
	d := &deferredUpgrade{}
	const version = "SELECT current_setting('server_version_num')::int/10000"
	if err := q.QueryRow(t.Context(), version).Scan(&d.source); err != nil {
		t.Fatal(err)
	}
	live := d.source
	old := objectIssue(14, 19, "pg19_objects")
	keep := []Finding{
		objectIssue(14, 18, "pg19_objects"),
		objectIssue(14, 19, "unrecognized"),
	}
	if live > 14 && live < 19 {
		keep = append(keep, objectIssue(live, 19, "pg19_objects"))
	}
	rows := append([]Finding{old}, keep...)
	if err := UpsertFindings(t.Context(), q, rows); err != nil {
		t.Fatal(err)
	}
	h.a.WithSupplementalDetector(d)
	if err := deferredCycle(t, h, 1); err != nil {
		t.Fatal(err)
	}
	verifyRetry(t, h, live, old.ObjectIdentifier)
	for _, f := range keep {
		if countFindingRows(t, q, upgradeCategory, f.ObjectIdentifier, "open") != 1 {
			t.Fatalf("retired an unverified entry %s", f.ObjectIdentifier)
		}
	}
}

func objectIssue(source, target int, key string) Finding {
	const id = "PostgreSQL %d to %d via pg_upgrade: %s"
	return Finding{
		Category: upgradeCategory, ObjectType: "server", Severity: "warning",
		ObjectIdentifier: fmt.Sprintf(id, source, target, key),
		Title:            "Objects block the upgrade",
		Detail: map[string]any{"source_major": source, "target_major": target,
			"check": key, "method": "pg_upgrade", "status": "block"},
	}
}
