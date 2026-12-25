package coordinator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Each subtest owns its copy. A concurrent owner is covered by TestSingleOwnerAndFencing.
func TestDiscoveryMissingObservation(t *testing.T) {
	for _, raw := range []string{
		`{}`, `null`, `{"recent_exec_ms":0}`, `{"ratio":0,"recent_exec_ms":null}`,
		`{"query_id":"42","prior_calls":100,"calls":100,"prior_exec_ms":10}`,
	} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			var d Discovery
			if err := json.Unmarshal([]byte(raw), &d); err != nil {
				t.Fatal(err)
			}
			assertObserved(t, d, false)
		})
	}
	var d Discovery
	if json.Unmarshal([]byte(`{"recent_exec_ms":"zero"}`), &d) == nil {
		t.Fatal("accepted non-numeric time")
	}
}

func assertObserved(t *testing.T, d Discovery, measured bool) {
	t.Helper()
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]json.RawMessage
	if err = json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"recent_exec_ms", "ratio"} {
		val, ok := v[k]
		if measured != ok || (ok && string(val) != "0") {
			t.Fatalf("measured=%t, %s reported as %s", measured, k, val)
		}
	}
}

func TestDiscoveryReadbackZeroAndReset(t *testing.T) {
	ctx := context.Background()
	c, id := pilotDatabase(t)
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("claim: %v", err)
	}
	_, err = c.Pool.Exec(ctx, `UPDATE sage.query_rollup_hourly SET exec_ms=0
 WHERE hour=date_trunc('hour', now())-interval '1 hour'`)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := e.discover(ctx)
	if err != nil || waiting {
		t.Fatalf("zero wait=%t: %v", waiting, err)
	}
	v, err := Latest(ctx, c.Pool, c.Database)
	if err != nil || v == nil || v.Discovery.PriorExecMS <= 0 || v.Discovery.Calls < 10 {
		t.Fatalf("lost baseline: %+v %v", v, err)
	}
	assertObserved(t, v.Discovery, true)
	// A resume must drop the earlier measurement when the new pair is unavailable.
	if err = e.finish(ctx, "waiting_observation", "more evidence"); err != nil {
		t.Fatal(err)
	}
	if err = Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
		t.Fatal(err)
	}
	e, err = c.claim(ctx, 0)
	if err != nil || e == nil {
		t.Fatalf("reclaim: %v", err)
	}
	if _, err = c.Pool.Exec(ctx, `UPDATE sage.query_rollup_hourly SET epoch_break=true`); err != nil {
		t.Fatal(err)
	}
	waiting, err = e.discover(ctx)
	if err != nil || !waiting {
		t.Fatalf("reset wait=%t: %v", waiting, err)
	}
	if err = e.finish(ctx, "waiting_observation", "reset"); err != nil {
		t.Fatal(err)
	}
	assertEmptyObservation(t, c, id)
}

func assertEmptyObservation(t *testing.T, c *Coordinator, id int64) {
	t.Helper()
	ctx := context.Background()
	var blank bool
	err := c.Pool.QueryRow(ctx, `SELECT discovery='{}'::jsonb AND evidence='{}'::jsonb
 FROM sage.review_investigation JOIN sage.review_observation USING(run_id)
 WHERE run_id=$1`, id).Scan(&blank)
	if err != nil || !blank {
		t.Fatalf("unmeasured discovery persisted a value: %v %v", blank, err)
	}
	// Rows written by the original producer carried zero with no query.
	for _, stmt := range []string{
		`UPDATE sage.review_investigation SET discovery='{"recent_exec_ms":0}' WHERE run_id=$1`,
		`UPDATE sage.review_observation SET evidence='{"recent_exec_ms":0}' WHERE run_id=$1`,
	} {
		if _, err = c.Pool.Exec(ctx, stmt, id); err != nil {
			t.Fatal(err)
		}
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || v.Observation == nil || v.State != "waiting_observation" {
		t.Fatalf("missing observation: %+v %v", v, err)
	}
	raw, err := json.Marshal(v)
	if err != nil || strings.Contains(string(raw), "recent_exec_ms") {
		t.Fatalf("legacy receipt surfaced a false duration: %v", err)
	}
}
