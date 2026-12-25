package outcomes

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

// Real ledger and credited-incident joins. Existing tests exercise a verdict
// changing concurrently with this read. Neither query writes or changes scope.
func TestLedgerHandoffCreditedIncidentPreservesBothIDs(t *testing.T) {
	p := outcomesDB(t, "ledger_handoff_credit")
	for i, table := range []string{"sage.action_log", "sage.plan", "sage.findings"} {
		exec(t, p, "SELECT setval(pg_get_serial_sequence($1,'id'),$2,false)", table,
			int64(1<<53+1+i))
	}
	actionID, planID := seedApprovedPlanStep(t, p)
	decision := id(t, p, "SELECT id FROM sage.decision WHERE action_log_id=$1", actionID)
	verification := id(t, p, `INSERT INTO sage.verification
		(decision_id,action_log_id,criterion,baseline,minimum_samples,next_evaluation_at,
		 hard_deadline_at,verdict) VALUES ($1,$2,'{}','{}',1,now(),now(),'success') RETURNING id`,
		decision, actionID)
	exec(t, p, `INSERT INTO sage.incident_avoided(kind,severity,credited_minutes,
		evidence_id,model_version,decision_id,action_log_id,verification_id,occurred_at)
		VALUES ('xid_wraparound','near_miss',30,'incident',1,$1,$2,$3,now())`,
		decision, actionID, verification)
	for _, key := range []string{"incident", "ev-orders-1"} {
		got := read(t, p, Query{Evidence: key})
		if len(got.Rows) != 1 || got.Summary.Changes != 1 {
			t.Fatalf("expected one credited action for %q", key)
		}
		r := got.Rows[0]
		if r.EvidenceID != "ev-orders-1" || r.ActionIDText != strconv.FormatInt(actionID, 10) ||
			r.PlanIDText != strconv.FormatInt(planID, 10) || r.FindingIDText != "9007199254740995" {
			t.Errorf("lost exact evidence context: %+v", r)
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			Match string `json:"matched_evidence_id"`
		}
		if err := json.Unmarshal(raw, &receipt); err != nil || receipt.Match != key {
			t.Errorf("requested evidence %q did not match receipt: %+v %v", key, receipt, err)
		}
	}
}

func TestLedgerHandoffKeepsDefaultShape(t *testing.T) {
	p := outcomesDB(t, "ledger_handoff_defaults")
	act := action(t, p, testNow.Add(-time.Hour), "vacuum", "success", "")
	got := read(t, p, Query{})
	if len(got.Rows) != 1 || got.Rows[0].ActionID != act {
		t.Fatal("default read lost its row")
	}
	raw, err := json.Marshal(got.Rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"matched_evidence_id", "action_id_text", "plan_id_text"} {
		if _, present := fields[key]; present {
			t.Errorf("unexpected %s on unfiltered request", key)
		}
	}
}

func TestLedgerHandoffNeverReadsAnAmbiguousStage(t *testing.T) {
	for _, tc := range []struct {
		db, key      string
		plan, action int64
	}{
		{"orders", "", 1, 1}, {"orders", " ", 1, 1}, {"orders", "e", 0, 1},
		{"orders", "e", 1, -1}, {"all", "e", 1, 1}, {"", "e", 1, 1},
	} {
		q := Query{Evidence: tc.key, PlanID: tc.plan, ActionID: tc.action}
		result, err := Read(t.Context(), nil, tc.db, q)
		if err == nil || len(result.Rows) != 0 || result.Summary.Changes != 0 {
			t.Errorf("invalid scope admitted: %+v", tc)
		}
	}
}

func TestLedgerHandoffUsesOnlyItsOwnRecoveryReceipt(t *testing.T) {
	p := outcomesDB(t, "ledger_stage_proof")
	act, plan := seedApprovedPlanStep(t, p)
	q := Query{PlanID: plan, ActionID: act, Evidence: "stage"}
	exec(t, p, `UPDATE sage.plan_step SET evidence_ids=ARRAY['stage'] WHERE plan_id=$1`, plan)
	if got := read(t, p, q); len(got.Rows) != 0 || got.Summary.Changes != 0 {
		t.Fatal("pending stage was marked as executed")
	}
	exec(t, p, `UPDATE sage.plan_step SET state='reverted' WHERE plan_id=$1`, plan)
	exec(t, p, `INSERT INTO sage.plan_event(plan_id,step_id,kind,actor,plan_hash,detail)
		SELECT plan_id,id,'step_reverted','engine',repeat('b',64),'{"to":"reverted"}'
		FROM sage.plan_step WHERE plan_id=$1`, plan)
	exec(t, p, `INSERT INTO sage.plan_event(plan_id,step_id,kind,actor,plan_hash,detail)
		SELECT plan_id,id,'step_reverted','engine',repeat('a',64),'{"to":"reverting"}'
		FROM sage.plan_step WHERE plan_id=$1`, plan)
	check := func(want string) {
		t.Helper()
		got := read(t, p, q)
		if len(got.Rows) != 1 || got.Rows[0].RollbackState != want ||
			got.Rows[0].ActionID != act || got.Rows[0].MatchedEvidenceID != "stage" {
			t.Fatalf("recovery expected %s, got %+v", want, got.Rows)
		}
	}
	check(RollbackInProgress)
	exec(t, p, `UPDATE sage.plan_step SET state='executed' WHERE plan_id=$1`, plan)
	check(RollbackAvailable)
	exec(t, p, `INSERT INTO sage.execution_attempt (database_name, content_hash,
		idempotency_key, operation, inverse, pre_state, effect_kind, source_action_id, state)
		VALUES ('orders','test','test','noop','', '{}','recovery',$1,'indeterminate')`, act)
	check(RollbackInProgress)
	exec(t, p, `UPDATE sage.action_log SET outcome='already_restored' WHERE id=$1`, act)
	check(RollbackRolledBack)
}
