package outcomes

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Synthetic PostgreSQL only. Read the wire, not the in-process struct. The
// watermark test covers a concurrent transaction and a dropped table.
func activityProofRow(t *testing.T, feed ActivityResult) map[string]any {
	t.Helper()
	if len(feed.Rows) != 1 || feed.Partial {
		t.Fatalf("expected one complete activity record: %+v", feed)
	}
	body, err := json.Marshal(feed.Rows[0])
	if err != nil || strings.Contains(string(body), "private-sample") {
		t.Fatalf("activity proof exposed private fields or failed: %v", err)
	}
	var row map[string]any
	if err := json.Unmarshal(body, &row); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestActivityProofBeforeAndAfter(t *testing.T) {
	p := outcomesDB(t, "activity_measurement")
	now := time.Now().UTC().Truncate(time.Second)
	start, end := now.Add(-time.Hour), now.Add(-time.Minute)
	a := action(t, p, start, "create_index", "success", "")
	verdict(t, p, a, "improved",
		`{"metric":"mean_exec_time","before":1.25,"after":0.5,"change_pct":-60}`, "")
	exec(t, p, `UPDATE sage.action_outcome SET decided_at=$3,window_start=$2,window_end=$3,
		evidence='{"comparison":{"before":{"mean_ms":1.25,"calls":9007199254740993},
			"after":{"mean_ms":0.5,"calls":187}},"private":"private-sample"}'
		WHERE action_log_id=$1`, a, start, end)
	r := activityProofRow(t, activityRead(t, p, ActivityQuery{Now: now}))
	m, ok := r["measurement"].(map[string]any)
	if !ok || m["before"] != 1.25 || m["after"] != 0.5 || m["metric"] != "mean_exec_time" ||
		m["before_calls"] != "9007199254740993" || m["after_calls"] != "187" ||
		m["window_start"] != start.Format(time.RFC3339) ||
		m["window_end"] != end.Format(time.RFC3339) || r["watch"] != nil {
		t.Fatalf("missing scoped evidence: %+v", r)
	}
	exec(t, p, `UPDATE sage.action_outcome SET window_start=$2,window_end=$3,
		evidence=jsonb_set(evidence,'{comparison,before,mean_ms}','2')
		WHERE action_log_id=$1`, a, end, start)
	r = activityProofRow(t, activityRead(t, p, ActivityQuery{Now: now}))
	m, ok = r["measurement"].(map[string]any)
	if !ok || m["before"] != 1.25 || m["after"] != 0.5 || m["before_calls"] != nil ||
		m["after_calls"] != nil || m["window_start"] != nil || m["window_end"] != nil {
		t.Fatalf("mismatched window or samples attached: %+v", m)
	}
}

func TestActivityProofNoFabricatedValues(t *testing.T) {
	p := outcomesDB(t, "activity_values")
	now := time.Now().UTC().Truncate(time.Second)
	a := action(t, p, now.Add(-time.Hour), "create_index", "success", "")
	for _, data := range []string{
		`{}`, `{"metric":"blocks_per_call","change_pct":-50}`,
		`{"metric":"blocks_per_call","before":42}`,
		`{"metric":"blocks_per_call","after":19}`,
		`{"metric":"blocks_per_call","before":0,"after":1}`,
		`{"metric":"blocks_per_call","before":10,"after":-5}`,
		`{"metric":"blocks_per_call","before":50,"after":25,"change_pct":20}`,
		`{"metric":"mean_exec_time","before":1,"after":"private-sample"}`,
	} {
		verdict(t, p, a, "improved", data, "")
		exec(t, p, `UPDATE sage.action_outcome SET decided_at=$1`, now)
		got := activityProofRow(t, activityRead(t, p, ActivityQuery{Now: now}))
		if got["measurement"] != nil {
			t.Fatalf("invented values for %s: %+v", data, got)
		}
	}
	verdict(t, p, a, "improved", `{"metric":"blocks_per_call","before":55,"after":0}`, "")
	row := activityProofRow(t, activityRead(t, p, ActivityQuery{Now: now}))
	m, ok := row["measurement"].(map[string]any)
	if !ok || m["after"] != float64(0) || m["before"] != float64(55) {
		t.Fatalf("dropped a measured zero: %+v", row)
	}
}

func TestActivityProofNoStaleMeasurement(t *testing.T) {
	p := outcomesDB(t, "activity_step_proof")
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(-3 * time.Hour)
	a, plan := seedApprovedPlanStep(t, p)
	exec(t, p, `UPDATE sage.action_log SET executed_at=$1 WHERE id=$2`, start, a)
	activityVerdict(t, p, a, start.Add(time.Hour), "regressed")
	exec(t, p, `UPDATE sage.plan_step SET verdict='regressed',
		metric='blocks_per_call',verdict_at=$1 WHERE plan_id=$2`, start.Add(2*time.Hour), plan)
	r := activityProofRow(t, activityRead(t, p, ActivityQuery{Now: now}))
	if r["verdict"] != "regressed" || r["outstanding"] != true ||
		r["measured"] != nil || r["measurement"] != nil {
		t.Fatalf("different judges or times mixed together: %+v", r)
	}
}

func TestActivityProofWatchNeedsAnActiveBidirectionalLink(t *testing.T) {
	p := outcomesDB(t, "activity_deadline")
	now := time.Now().UTC().Truncate(time.Second)
	next, limit := now.Add(5*time.Minute), now.Add(20*time.Minute)
	a := action(t, p, now.Add(-time.Minute), "create_index", "monitoring", "")
	d := id(t, p, `INSERT INTO sage.decision(feature,intent,verdict,risk_tier,reason,
		action_log_id,evidence_id) VALUES ('index','create_index','queue_approval','moderate',
		'private-sample',$1,'ev-watch-1') RETURNING id`, a)
	w := id(t, p, `INSERT INTO sage.verification
		(decision_id,action_log_id,criterion,baseline,minimum_samples,
		next_evaluation_at,hard_deadline_at,verdict) VALUES
		($1,$2,'{"key":"private-sample"}','{}',20,$3,$4,'extended') RETURNING id`, d, a, next, limit)
	readWatch := func() map[string]any {
		t.Helper()
		got := activityProofRow(t, activityRead(t, p, ActivityQuery{Now: now}))
		watch, _ := got["watch"].(map[string]any)
		return watch
	}
	if v := readWatch(); v["deadline"] != nil || v["next"] != nil {
		t.Fatalf("unlinked watch: %+v", v)
	}
	exec(t, p, `UPDATE sage.action_log SET verification_id=$1 WHERE id=$2`, w, a)
	if v := readWatch(); v["state"] != "extended" || v["next"] != next.Format(time.RFC3339) ||
		v["deadline"] != limit.Format(time.RFC3339) {
		t.Fatalf("active verification not visible: %+v", v)
	}
	exec(t, p, `UPDATE sage.verification SET next_evaluation_at=hard_deadline_at+interval '1s'`)
	if v := readWatch(); v["deadline"] != nil || v["next"] != nil {
		t.Fatalf("impossible timer: %+v", v)
	}
	exec(t, p, `UPDATE sage.verification SET next_evaluation_at=$1,completed_at=$2`, next, now)
	if v := readWatch(); v["deadline"] != nil || v["next"] != nil {
		t.Fatalf("completed watch: %+v", v)
	}
	exec(t, p, `UPDATE sage.verification SET action_log_id=NULL,completed_at=NULL`)
	if v := readWatch(); v["deadline"] != nil || v["next"] != nil {
		t.Fatalf("mismatched reverse link: %+v", v)
	}
}

func TestActivityProofAbsentDoesNotMeanZero(t *testing.T) {
	for _, raw := range []string{
		`{"metric":"blocks_per_call","before":22}`,
		`{"metric":"blocks_per_call","before":22,"after":null}`,
		`{"metric":"blocks_per_call","before":1e-290,"after":1e120}`,
		`{"metric":"blocks_per_call","before":20,"after":-1}`,
		`{"before":3,"after":0}`,
	} {
		if m, why := measuredOf(VerdictImproved, []byte(raw), ""); m != nil || why == "" {
			t.Fatalf("unsupported effect from %s: %+v reason %q", raw, m, why)
		}
	}
	for _, raw := range []string{
		`{"metric":"mean_exec_time","change_pct":-100}`,
		`{"metric":"mean_exec_time","before":10,"after":0}`,
	} {
		if m, why := measuredOf(VerdictImproved, []byte(raw), ""); why != "" ||
			m == nil || m.ChangePct != -100 || m.Metric != "mean_exec_time" {
			t.Fatalf("real zero or percentage missing: %+v %q", m, why)
		}
	}
}
