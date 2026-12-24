package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/policy"
)

func TestEffectSpecialistCanceledSignalRecorded(t *testing.T) {
	pool := concDB(t)
	backend := startSleepingBackend(t, pool, 15)
	e, _ := cancelExecutor(pool, executeVerdict())
	ctx := t.Context()
	f := insertCancelFinding(t, pool)
	req := BackendCancel{Target: sleeperIdentity(t, pool, backend), ObservedAt: time.Now(),
		FindingID: f, ApprovedBy: 4}
	mustExec(t, pool, ctx, `CREATE FUNCTION public.fail_signal() RETURNS trigger AS $$
  BEGIN RAISE EXCEPTION 'lost signal receipt'; END $$ LANGUAGE plpgsql;
  CREATE TRIGGER fail_signal BEFORE INSERT ON sage.action_log FOR EACH ROW
   EXECUTE FUNCTION public.fail_signal()`)
	id, err := e.CancelBackend(ctx, req)
	backend.waitCancelled(t)
	if !errors.Is(err, ErrExecutedButUnrecorded) || id != 0 {
		t.Fatalf("lost signal receipt = %d, %v", id, err)
	}
	var recorded bool
	err = pool.QueryRow(ctx, `SELECT pre_state->>'pid'=$1::int::text
  AND pre_state->>'backend_start' IS NOT NULL AND state='executed_but_unrecorded'
  FROM sage.execution_attempt WHERE effect_kind='backend_cancel'`, backend.pid).Scan(&recorded)
	if err != nil || !recorded {
		t.Fatalf("missing cancellation evidence = %v, %v", recorded, err)
	}
	if _, err := e.CancelBackend(ctx, req); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("second signal after ambiguous first signal = %v", err)
	}
}

func TestEffectExposurePriorAndRecoveryDrift(t *testing.T) {
	f := newExposureFixture(t, "GRANT SELECT ON $T TO PUBLIC")
	fid := f.ap15Finding(t)
	e := exposureExecutor(f.pool, policy.ExposureModeEnforce, true)
	ctx := t.Context()
	e.runExposureRemediations(ctx, false)
	if got := f.publicPrivileges(t); got != "" {
		t.Fatalf("PUBLIC retained %s", got)
	}
	var action int64
	var present bool
	err := f.pool.QueryRow(ctx, `SELECT a.action_id,a.state='recorded' AND
  a.pre_state->'exposure_prior'->>'oid'=to_regclass($2)::oid::text AND
  a.pre_state->'exposure_prior'->'public' ? 'SELECT'
  FROM sage.execution_attempt a JOIN sage.action_log al ON al.id=a.action_id
  WHERE al.finding_id=$1`, fid, f.qual).Scan(&action, &present)
	if err != nil || !present || action <= 0 {
		t.Fatalf("prior ACL evidence = %d %t %v", action, present, err)
	}
	mustExec(t, f.pool, ctx, "GRANT UPDATE ON "+f.qual+" TO PUBLIC")
	if err := e.RollbackAction(ctx, action, "manual"); !errors.Is(err, errTargetChanged) {
		t.Fatalf("intervening ACL was not protected: %v", err)
	}
	if got := f.publicPrivileges(t); got != "UPDATE" {
		t.Fatalf("operator ACL overwritten: %s", got)
	}
}

func TestEffectRetentionFencesUnknownCommit(t *testing.T) {
	pool, ctx := requireDB(t)
	table := retentionTable(t, pool)
	e := retentionExecutor(pool, policy.SerializePark)
	req := retentionRequest(table, &retentionStub{pool: pool, table: table})
	calls := 0
	req.Delete = func(ctx context.Context, run RetentionExecution) (RetentionOutcome, error) {
		calls++
		var ready bool
		err := pool.QueryRow(ctx, `SELECT state='indeterminate' AND
   pre_state->>'reviewed_bound'='50' AND pre_state->>'cutoff' IS NOT NULL
   FROM sage.execution_attempt WHERE source_action_id=$1 AND effect_kind='retention'`,
			run.ActionID).Scan(&ready)
		if err != nil || !ready {
			t.Fatalf("unfenced batch: %t %v", ready, err)
		}
		return RetentionOutcome{}, context.DeadlineExceeded
	}
	for range 2 {
		if _, err := e.ExecuteRetention(ctx, req); !errors.Is(err, ErrIndeterminate) {
			t.Fatalf("ambiguous retention returned %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("ambiguous batch ran %d times", calls)
	}
}

func TestEffectReplaceUnrecordedCannotRebuild(t *testing.T) {
	f := newReplaceFixture(t, "b")
	f.must(t, `CREATE TABLE public.fail_replace_only(id bigint);
 CREATE FUNCTION public.fail_replace() RETURNS trigger AS $$
  BEGIN
   IF EXISTS (SELECT FROM public.fail_replace_only WHERE id=NEW.finding_id) THEN
    RAISE EXCEPTION 'replace ledger disabled';
   END IF;
   RETURN NEW;
  END $$ LANGUAGE plpgsql;
  CREATE TRIGGER fail_replace BEFORE INSERT ON sage.action_log FOR EACH ROW
   EXECUTE FUNCTION public.fail_replace()`)
	t.Cleanup(func() {
		f.must(t, `DROP TRIGGER fail_replace ON sage.action_log;
   DROP FUNCTION public.fail_replace();DROP TABLE public.fail_replace_only`)
	})
	const insertFailure = "INSERT INTO public.fail_replace_only VALUES ($1)"
	if _, err := f.pool.Exec(f.ctx, insertFailure, f.findingID); err != nil {
		t.Fatal(err)
	}
	if id, err := f.run(); id != 0 || !errors.Is(err, ErrExecutedButUnrecorded) {
		t.Fatalf("lost replacement ledger id=%d err=%v", id, err)
	}
	if _, valid := f.index(f.newIndex); !valid {
		t.Fatal("replacement missing")
	}
	if exists, _ := f.index(f.oldIndex); exists {
		t.Fatal("old index still present")
	}
	if _, err := f.run(); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("replacement replay = %v", err)
	}
	var unresolved bool
	err := f.pool.QueryRow(f.ctx, `SELECT pre_state->>'replaced_index_oid'=$2::bigint::text
  AND state='executed_but_unrecorded' AND operation LIKE '%DROP INDEX%'
  FROM sage.execution_attempt WHERE finding_id=$1`, f.findingID, f.oldOID).Scan(&unresolved)
	if err != nil || !unresolved {
		t.Fatalf("lost ownership evidence=%v err=%v", unresolved, err)
	}
}

func TestEffectReplaceResumeRefusesReusedNewName(t *testing.T) {
	f := newReplaceFixture(t, "b")
	f.exec.replaceHooks = replaceHooks{afterCreate: func(context.Context) error {
		return errSimulatedCrash
	}}
	if _, err := f.run(); !errors.Is(err, errSimulatedCrash) {
		t.Fatalf("crash = %v", err)
	}
	f.must(t, "DROP INDEX "+f.newIndex+"; CREATE INDEX "+f.bare+"_a_b ON "+f.table+" (a,b)")
	err := f.restarted().ResumeIndexReplaces(f.ctx)
	if !errors.Is(err, ErrReplaceIdentityChanged) {
		t.Fatalf("resume with replaced new index = %v", err)
	}
	for _, name := range []string{f.oldIndex, f.newIndex} {
		if _, valid := f.index(name); !valid {
			t.Errorf("expected %s preserved", name)
		}
	}
}

func TestEffectCustodianDurableIntent(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.orders(a int,b int)")
	p := CustodianProposal{Feature: "maintenance", SQL: "ANALYZE public.orders",
		TargetObjects: []string{"public.orders"}}
	r := custodianRun{executor: e, proposal: p, finding: custodianFinding(p)}
	id, err := r.execute(ctx, ActionPolicyDecision{})
	if err != nil || id <= 0 {
		t.Fatalf("custodian receipt = %d, %v", id, err)
	}
	var ok bool
	err = pool.QueryRow(ctx, `SELECT effect_kind='custodian' AND state='recorded' AND
  finding_id IS NULL AND pre_state->>'feature'='maintenance'
  FROM sage.execution_attempt WHERE action_id=$1`, id).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("custodian attempt=%v err=%v", ok, err)
	}
}
