package backendguard

import (
	"encoding/json"
	"testing"
	"time"
)

func TestLockReviewBindsSessionRoleWaitAndDatabase(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w := LockWitness{Role: "app", RoleID: 300, DatabaseID: 80, WaiterPID: 423,
		WaiterStart: base, WaiterQuery: base.Add(time.Minute), WaitSince: base.Add(2 * time.Minute),
		ReaderPID: 99, ReaderStart: base, Relation: 9381, LockSince: base.Add(30 * time.Second)}
	key := func(r LockWitness) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"pid": 45, "query_id": 9052468970318007801,
			"query_start": base.Add(time.Second), "backend_start": base, "app_name": "deploy",
			"query": "ALTER TABLE t ADD COLUMN n int", "lock_witness": r})
		if err != nil {
			t.Fatal(err)
		}
		return SignalGeneration("db", "lock_chain", "SELECT pg_cancel_backend(45);", raw)
	}
	gen := key(w)
	if gen == "" {
		t.Fatal("missing generation")
	}
	for _, change := range []func(*LockWitness){
		func(v *LockWitness) { v.Role = "another" }, func(v *LockWitness) { v.DatabaseID++ },
		func(v *LockWitness) { v.ReaderPID++ }, func(v *LockWitness) { v.Relation++ },
		func(v *LockWitness) { v.WaiterQuery = base.Add(62 * time.Second) },
		func(v *LockWitness) { v.WaitSince = base.Add(61 * time.Second) },
	} {
		c := w
		change(&c)
		if got := key(c); got == "" || got == gen {
			t.Fatalf("target changed without a new review: %+v", c)
		}
	}
	for _, bad := range []LockWitness{{}, {Role: "app", RoleID: 300}, {WaiterPID: 45}} {
		if key(bad) != "" {
			t.Fatalf("unbound witness %+v", bad)
		}
	}
}
