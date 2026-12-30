package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/migration/validation"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
)

const requestedValidation = "alter table public.g7_orders validate constraint nn;"
const addNamedNN = "ALTER TABLE public.g7_orders ADD CONSTRAINT nn NOT NULL v NOT VALID"

type pendingValidation struct {
	e      *Executor
	ctx    context.Context
	q      *store.ActionStore
	digest string
}

func newPendingValidation(t *testing.T) pendingValidation {
	t.Helper()
	db, ctx := isolatedSageDB(t)
	e := concExecutor(t, db, 3000)
	e.cfg.CloudEnvironment = "postgres"
	e.WithDatabaseName(db.Config().ConnConfig.Database)
	q := store.NewActionStore(db)
	e.WithActionStore(q, "approval")
	f := pendingValidation{e: e, ctx: store.WithChangeOwner(ctx), q: q}
	mustExec(t, db, ctx, `CREATE TABLE public.g7_orders(id int, v int);
		INSERT INTO public.g7_orders VALUES (1, 3), (2, NULL)`)
	var version int
	err := db.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version)
	if err != nil {
		t.Fatal(err)
	}
	if version < 180000 || !ASTValidationAvailable() {
		mustExec(t, db, ctx, `ALTER TABLE public.g7_orders
			ADD CONSTRAINT nn CHECK (v IS NOT NULL) NOT VALID`)
		f.refuse(t, requestedValidation, strings.Repeat("a", 64), 7)
		f.assertRows(t, false, true)
		return f
	}
	mustExec(t, db, ctx, addNamedNN)
	target := validation.Target{Schema: "public", Table: "g7_orders", Constraint: "nn"}
	proof, err := validation.Inspect(ctx, db, target)
	if err != nil || !proof.Pending() || len(proof.Digest()) != 64 {
		t.Fatalf("inspect pending target, state=%q err=%v", proof.State, err)
	}
	f.digest = proof.Digest()
	return f
}

func (f pendingValidation) assertRows(t *testing.T, validated, hasNull bool) {
	t.Helper()
	var valid, marked, data bool
	err := f.e.pool.QueryRow(f.ctx, `SELECT c.convalidated, a.attnotnull,
		(SELECT count(*)=2 AND count(*) FILTER (WHERE id=1 AND v=3)=1
			AND count(*) FILTER (WHERE id=2 AND CASE WHEN $1 THEN v IS NULL ELSE v=8 END)=1
		 FROM public.g7_orders)
		FROM pg_constraint c JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attname='v'
		WHERE c.conrelid='public.g7_orders'::regclass AND c.conname='nn'`, hasNull).
		Scan(&valid, &marked, &data)
	if err != nil || !data || valid != validated || (validated && !marked) {
		t.Fatalf("valid=%t attnotnull=%t data intact=%t err=%v", valid, marked, data, err)
	}
}

func (f pendingValidation) refuse(t *testing.T, sql, proof string, user int) {
	t.Helper()
	id, err := f.e.ProposeValidation(f.ctx, sql, proof, user)
	var clean bool
	read := f.e.pool.QueryRow(f.ctx, `SELECT NOT EXISTS (SELECT FROM sage.action_queue)
		AND NOT EXISTS (SELECT FROM sage.findings WHERE category='validate_not_null')`).Scan(&clean)
	if err == nil || id != 0 || !clean || read != nil {
		t.Fatalf("invalid proposal id=%d err=%v clean=%t read=%v", id, err, clean, read)
	}
}

func (f pendingValidation) propose(t *testing.T) store.QueuedAction {
	t.Helper()
	id, err := f.e.ProposeValidation(f.ctx, requestedValidation, f.digest, 7)
	if err != nil || id <= 0 {
		t.Fatalf("propose id=%d, err=%v", id, err)
	}
	a, err := f.q.GetByID(f.ctx, id)
	if err != nil || a.Status != "pending" || a.ActionType != "alter_table" ||
		a.ActionRisk != "high" || a.ProposedSQL != validationDDL || a.RollbackSQL != "" ||
		a.PreconditionHash != f.digest || a.IdentityKey != "validate_not_null:"+f.digest ||
		a.ProposedBy != "user:7" || a.FindingID <= 0 || !a.ExpiresAt.After(a.ProposedAt) {
		t.Fatalf("queue entry=%+v err=%v", a, err)
	}
	var bound bool
	err = f.e.pool.QueryRow(f.ctx, `SELECT status='open' AND category='validate_not_null'
		AND recommended_sql=$2 AND detail->>'proof'=$3 AND detail->>'column'='v'
		AND COALESCE(rollback_sql,'')='' AND acted_on_at IS NULL
		FROM sage.findings WHERE id=$1`, a.FindingID, a.ProposedSQL, f.digest).Scan(&bound)
	if err != nil || !bound {
		t.Fatalf("finding bound=%t err=%v", bound, err)
	}
	return *a
}

func (f pendingValidation) approve(t *testing.T, a store.QueuedAction) store.QueuedAction {
	t.Helper()
	ctx := store.WithExpectedProposal(f.ctx, a.ProposalRef())
	got, err := f.q.Approve(ctx, a.ID, 8)
	if err != nil || got.Status != "approved" || got.ProposalRef() != a.ProposalRef() {
		t.Fatalf("approval=%+v err=%v", got, err)
	}
	return *got
}

func TestMigrationValidationRefusesInvalidOrUnboundEvidence(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return // The legacy-server or parserless rejection was asserted in setup.
	}
	f.refuse(t, "", f.digest, 7)
	f.refuse(t, requestedValidation+" SELECT 1", f.digest, 7)
	f.refuse(t, "ALTER TABLE g7_orders VALIDATE CONSTRAINT nn", f.digest, 7)
	f.refuse(t, requestedValidation, f.digest, 0)
	f.refuse(t, requestedValidation, "", 7)
	f.refuse(t, requestedValidation, strings.Repeat("?", 64), 7)
	f.refuse(t, requestedValidation, strings.Repeat("0", 64), 7)
	f.e.cfg.CloudEnvironment = "cloud-sql"
	f.refuse(t, requestedValidation, f.digest, 7)
	f.e.cfg.CloudEnvironment = "postgres"
	f.e.WithEmergencyStopCheck(func(context.Context) bool { return true })
	f.refuse(t, requestedValidation, f.digest, 7)
	f.e.WithEmergencyStopCheck(func(context.Context) bool { return false })
	mustExec(t, f.e.pool, f.ctx, `ALTER TABLE sage.action_queue
		ADD CONSTRAINT g7_fault CHECK (action_type <> 'alter_table')`)
	f.refuse(t, requestedValidation, f.digest, 7)
	mustExec(t, f.e.pool, f.ctx, "ALTER TABLE sage.action_queue DROP CONSTRAINT g7_fault")
	mustExec(t, f.e.pool, f.ctx, "ALTER TABLE public.g7_orders DROP CONSTRAINT nn")
	mustExec(t, f.e.pool, f.ctx, addNamedNN)
	id, err := f.e.ProposeValidation(f.ctx, requestedValidation, f.digest, 7)
	if id != 0 || !errors.Is(err, ErrValidationChanged) {
		t.Fatalf("stale catalog accepted id=%d err=%v", id, err)
	}
	f.assertRows(t, false, true)
}

func TestMigrationValidationConcurrentProposalsAreOneQuestion(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	type result struct {
		id  int
		err error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() {
			id, err := f.e.ProposeValidation(f.ctx, requestedValidation, f.digest, 7)
			done <- result{id, err}
		}()
	}
	first, second := <-done, <-done
	if first.err != nil || second.err != nil || first.id <= 0 || first.id != second.id {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	a := f.propose(t)
	var once bool
	err := f.e.pool.QueryRow(f.ctx, `SELECT count(*)=1 AND
		NOT EXISTS (SELECT FROM sage.execution_attempt) AND
		NOT EXISTS (SELECT FROM sage.action_log)
		FROM sage.action_queue WHERE finding_id=$1`, a.FindingID).Scan(&once)
	if err != nil || !once || a.ID != first.id {
		t.Fatalf("duplicate or premature execution=%v id=%d err=%v", !once, a.ID, err)
	}
	f.assertRows(t, false, true)
}

func TestMigrationValidationChecksFreshPolicyAndEvidence(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	refuse := func(label string) {
		t.Helper()
		got, err := f.e.RunApprovedAction(f.ctx, a, 8)
		if err == nil || got.ActionLogID != 0 {
			t.Fatalf("%s accepted result=%+v err=%v", label, got, err)
		}
		f.assertRows(t, false, false)
	}
	doc := policy.UnattendedProfile()
	doc.AllowedChangeClasses = []policy.ChangeClass{policy.ChangeAnalyze}
	f.e.EnableStandingPolicyDocument(doc, time.Now)
	refuse("held class")
	withTestStandingGate(f.e)
	f.e.WithEmergencyStopCheck(func(context.Context) bool { return true })
	refuse("emergency stop")
	f.e.WithEmergencyStopCheck(func(context.Context) bool { return false })
	a.PreconditionHash = ""
	refuse("missing proof")
	a.PreconditionHash = f.digest
	mustExec(t, f.e.pool, f.ctx, "ALTER TABLE public.g7_orders DROP CONSTRAINT nn")
	mustExec(t, f.e.pool, f.ctx, addNamedNN)
	refuse("same-name replacement")
}
