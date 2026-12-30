package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/drill"
)

// Stable registration, different physical source or restore program. Seed only the
// control database. No actual program is executed. Each read sees one stable fixture.
func TestRestoreEvidenceSameRegistration(t *testing.T) {
	control := auditPool(t, "method_history")
	first := auditPool(t, "original_orders")
	other := auditPool(t, "new_orders")
	store := drill.NewStore(control)
	const quick, slow = "/opt/local-copy", "/opt/remote-copy"
	add := func(pool *pgxpool.Pool, method string, hours int, duration float64) {
		at := drillNow.Add(time.Duration(hours) * time.Hour)
		row := drillPass("orders", at, duration)
		row.Provider = clone.CommandAdapter
		row.Invariants = append(row.Invariants, storedIdentity(t, pool, method),
			drill.Invariant{Name: "backup_age", Status: drill.StatusPass})
		if id, err := store.Record(t.Context(), row); err != nil || id <= 0 {
			t.Fatalf("method fixture returned %d, err=%v", id, err)
		}
	}
	for i := -12; i <= -8; i++ {
		add(first, quick, i, 90)
	}
	check := func(pool *pgxpool.Pool, program string, fresh bool, seconds float64) {
		t.Helper()
		expectMethod(t, control, pool, program, fresh, seconds)
	}
	check(first, quick, true, 90)
	check(other, quick, false, 0)
	check(first, slow, true, 0)
	for i := -7; i <= -3; i++ {
		add(first, slow, i, 600)
		if i < -3 {
			check(first, slow, true, 0)
		}
	}
	check(first, slow, true, 600)
	add(other, slow, -2, 720)
	check(other, slow, true, 0)
	check(first, slow, false, 0)
}

func expectMethod(t *testing.T, control, pool *pgxpool.Pool,
	program string, fresh bool, seconds float64) {
	t.Helper()
	mgr, _, reads := drillFleetOn(t, pool, "none", func(string) *pgxpool.Pool { return control })
	reads.cfg.Drill.Command.RestoreArgv = []string{program}
	reads.cfg.Drill.Command.DestroyArgv = []string{"/opt/remove-copy"}
	rows, rec, err := reads.read(t.Context(), mgr.GetInstance("orders"), 1, drillNow)
	if err != nil || (rec.Status == drill.RecoverPassed) != fresh {
		t.Errorf("fresh=%v, got %q, err=%v", fresh, rec.Status, err)
	}
	if !fresh && (len(rows) != 0 || rec.LastPass != nil || rec.Latest != nil || rec.Reason == "") {
		t.Errorf("same-ID replacement exposed %d unrelated rows or no explanation", len(rows))
	}
	got := rec.NextRestore
	if (got == nil) != (seconds == 0) || got != nil && got.Seconds != seconds {
		t.Errorf("forecast %+v, want %.0f seconds with zero meaning unknown", got, seconds)
	}
}

// Decode the stored JSON as an older reader would. These fields are absent in 2.7.1.
// The identifiers deliberately use only catalog identity and the executable scope.
func storedIdentity(t *testing.T, pool *pgxpool.Pool, program string) drill.Invariant {
	t.Helper()
	var ref string
	err := pool.QueryRow(t.Context(), `
        SELECT system_identifier::text || '/' || d.oid::text || '/' || d.datname::text
        FROM pg_control_system(), pg_database d WHERE d.datname=current_database()`).Scan(&ref)
	if err != nil || ref == "" {
		t.Fatalf("source catalog identity unavailable, err=%v", err)
	}
	id := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	raw, err := json.Marshal(map[string]string{
		"name": "database", "status": drill.StatusPass,
		"source_id": id(ref), "command_id": id(clone.CommandScope([]string{program})),
	})
	if err != nil {
		t.Fatal(err)
	}
	var result drill.Invariant
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}
