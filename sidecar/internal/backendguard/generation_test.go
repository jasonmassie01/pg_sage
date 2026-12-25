package backendguard

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"
)

// Pure identity formation. PostgreSQL statement readback is exercised by the
// executor and both HTTP routes using disposable sleeping fixtures.
const signalCancelTest = "SELECT pg_cancel_backend(5);"

func ordinaryEvidence() map[string]any {
	return map[string]any{
		"pid": 5, "app_name": "", "query": "SELECT 3", "query_id": int64(9007199254740992),
		"backend_start": "2026-07-01T00:00:00Z", "query_start": "2026-07-01T00:30:00Z",
		"root_blocker_state": "active",
	}
}

func testGeneration(t *testing.T, db, category, sql string, d map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	gen := SignalGeneration(db, category, sql, raw)
	if gen != "" && (len(gen) != 67 || !strings.HasPrefix(gen, "v1:")) {
		t.Fatal("invalid or revealing generation")
	}
	return gen
}

func TestOrdinarySignalGeneration(t *testing.T) {
	d := ordinaryEvidence()
	g := testGeneration(t, "orders", "lock_chain", signalCancelTest, d)
	if g == "" || g == testGeneration(t, "billing", "lock_chain", signalCancelTest, d) {
		t.Fatal("generation not scoped to database")
	}
	changes := map[string]any{
		"backend_start": "2026-07-01T00:00:00.000001Z", "app_name": "another",
		"query_start": "2026-07-01T00:30:00.000001Z", "query_id": int64(9007199254740993),
		"query": "SELECT 4",
	}
	for name, v := range changes {
		m := maps.Clone(d)
		m[name] = v
		next := testGeneration(t, "orders", "lock_chain", signalCancelTest, m)
		if next == g || next == "" {
			t.Errorf("generation ignores %s", name)
		}
	}
	d["query_start"] = "2026-06-30T20:30:00-04:00"
	d["total_blocked"] = 8
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := testGeneration(t, "orders", "lock_chain", signalCancelTest, d); got != g {
				t.Error("same instant and session changed generation")
			}
		})
	}
	wg.Wait()
	d["query_id"] = int64(0)
	c := testGeneration(t, "orders", "runaway_query", signalCancelTest, d)
	end := testGeneration(t, "orders", "runaway_query", "SELECT pg_terminate_backend(5)", d)
	if c == "" || end == "" || c == end {
		t.Fatal("zero query ID lost or operation not bound")
	}
}

func TestOrdinarySignalGenerationRefusesGaps(t *testing.T) {
	for _, raw := range []string{"", "{", "null", "[]", "{}"} {
		if SignalGeneration("orders", "lock_chain", signalCancelTest, []byte(raw)) != "" {
			t.Fatalf("accepted invalid detail %q", raw)
		}
	}
	for k, v := range map[string]any{
		"app_name": nil, "backend_start": "bad", "query_start": "2026-06-01T00:00:00Z",
		"query_id": nil, "query": "  ", "pid": 6,
	} {
		d := ordinaryEvidence()
		d[k] = v
		if testGeneration(t, "orders", "lock_chain", signalCancelTest, d) != "" {
			t.Errorf("accepted invalid %s", k)
		}
	}
	for _, sql := range []string{"", "SELECT pg_cancel_backend(5); SELECT 1",
		"SELECT pg_cancel_backend(0)", "ANALYZE x"} {
		if testGeneration(t, "orders", "lock_chain", sql, ordinaryEvidence()) != "" {
			t.Error("invalid operation received a generation")
		}
	}
	if testGeneration(t, "", "lock_chain", signalCancelTest, ordinaryEvidence()) != "" {
		t.Fatal("empty database received a generation")
	}
}
