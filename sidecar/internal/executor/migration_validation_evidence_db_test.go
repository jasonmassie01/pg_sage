package executor

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/migration/validation"
)

func TestMigrationValidationCommitProofSurvivesLostReceipt(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	mustExec(t, f.e.pool, f.ctx, `ALTER TABLE sage.action_log ADD CONSTRAINT g7_no_record
		CHECK (action_type <> 'validate_not_null')`)
	result, err := f.e.RunApprovedAction(f.ctx, a, 8)
	f.assertRows(t, true, false)
	var proven bool
	read := f.e.pool.QueryRow(f.ctx, `SELECT COALESCE(
		x.state='executed_but_unrecorded' AND x.action_id IS NULL AND q.action_log_id IS NULL
		AND x.pre_state->'validation_commit'->>'proof'=$2
		AND x.pre_state->'validation_commit'->>'attempt_id'=x.id::text
		AND x.pre_state->'validation_commit'->>'queue_id'=q.id::text
		AND x.pre_state->'validation_commit'->>'decision_id'=x.decision_id::text
		AND x.pre_state->'validation_commit'->>'constraint_oid'=c.oid::text
		AND x.pre_state->'validation_commit'->>'table_oid'=c.conrelid::text
		AND x.pre_state->'validation_commit'->>'worker'=q.worker
		AND NOT EXISTS (SELECT FROM sage.action_log WHERE finding_id=q.finding_id),false)
		FROM sage.action_queue q JOIN sage.execution_attempt x ON q.finding_id=x.finding_id
		JOIN pg_constraint c ON c.conrelid='public.g7_orders'::regclass AND c.conname='nn'
		WHERE q.id=$1`, a.ID, f.digest).Scan(&proven)
	if !errors.Is(err, ErrExecutedButUnrecorded) || result.ActionLogID != 0 ||
		!proven || read != nil {
		t.Fatalf("proven=%v result=%+v err=%v read=%v", proven, result, err, read)
	}
}

func TestMigrationValidationNoGenericProposals(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	a := f.propose(t)
	p, err := f.e.ProposeFindingForApproval(f.ctx, int64(a.FindingID),
		ProposalOrigin{Via: ProposedViaAskSage, By: "user:8"})
	if err == nil || p.QueueID != 0 {
		t.Errorf("generic request returned another user's queue=%+v err=%v", p, err)
	}
	if id, err := f.e.ProposeValidation(f.ctx, validationDDL, f.digest, 8); err == nil || id != 0 {
		t.Errorf("mismatched requester received proposal=%d err=%v", id, err)
	}
	finding := analyzer.Finding{Category: validationKind, RecommendedSQL: validationDDL,
		ActionRisk: "high"}
	id, err := f.e.proposeForApproval(f.ctx, a.FindingID, finding, nil)
	var one bool
	read := f.e.pool.QueryRow(f.ctx, `SELECT count(*)=1 AND min(id)=$1
		FROM sage.action_queue WHERE finding_id=$2`, a.ID, a.FindingID).Scan(&one)
	if err == nil || id != 0 || read != nil || !one {
		t.Fatalf("duplicate proposal=%d err=%v one=%v read=%v", id, err, one, read)
	}
	f.assertRows(t, false, true)
}

func TestMigrationValidationNoGenericDDL(t *testing.T) {
	for _, path := range []string{"manual", "background", "source", "unqualified"} {
		t.Run(path, func(t *testing.T) {
			f := newPendingValidation(t)
			if f.digest == "" {
				return
			}
			mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
			sql := validationDDL
			if path == "unqualified" {
				sql = `ALTER TABLE g7_orders VALIDATE CONSTRAINT nn`
			}
			id := concFinding(t, f.e.pool, "g7_orders", sql)
			if path == "source" {
				mustExec(t, f.e.pool, f.ctx, `UPDATE sage.findings
					SET detail='{"source":"migration_validation"}'::jsonb`)
			}
			var err error
			if path == "background" {
				finding := analyzer.Finding{Category: "other", RecommendedSQL: sql}
				err = f.e.runFindingSQL(f.ctx, finding, ActionPolicyDecision{})
			} else {
				user := 8
				_, err = f.e.ExecuteManual(f.ctx, id, sql, "", &user)
			}
			var clean bool
			read := f.e.pool.QueryRow(f.ctx, `SELECT NOT EXISTS (
				SELECT FROM sage.execution_attempt WHERE finding_id=$1)`, id).Scan(&clean)
			f.assertRows(t, false, false)
			if err == nil || !clean || read != nil {
				t.Fatalf("unbound execution=%v no attempt=%v read=%v", err, clean, read)
			}
		})
	}
}

// A trigger may raise 23502 on a different table while our column is clean.
func TestMigrationValidationDoesNotBlameUnrelatedNULL(t *testing.T) {
	target := validation.Target{Schema: "public", Table: "g7_orders", Constraint: "nn"}
	run := validationScan{target: target,
		before: validation.Proof{Target: target, Column: "v"}}
	for _, fields := range [][3]string{
		{"", "", ""}, {"audit", "g7_orders", "v"}, {"public", "log", "v"},
		{"public", "g7_orders", "other"},
	} {
		pg := &pgconn.PgError{Code: "23502", SchemaName: fields[0],
			TableName: fields[1], ColumnName: fields[2]}
		state, err := run.result(wrapDDLError(pg))
		if state != "failed" || err == nil || errors.Is(err, errValidationNulls) {
			t.Errorf("fields=%v state=%q err=%v", fields, state, err)
		}
	}
}
