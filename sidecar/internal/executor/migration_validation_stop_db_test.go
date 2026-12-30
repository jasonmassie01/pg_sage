package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A failed admission after the attempt was persisted is not an attempted scan.
// Retain the exact proposal on the attempt while telling operators what stopped it.
func TestMigrationValidationStopBeforeScanRecordsOnlyProposal(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	a := f.approve(t, f.propose(t))
	stopped := f.afterAttempt(t, a, func() {
		f.e.WithEmergencyStopCheck(func(context.Context) bool { return true })
	})
	result, err := f.e.RunApprovedAction(f.ctx, a, 8)
	f.assertRows(t, false, true)
	var held bool
	var detail string
	read := f.e.pool.QueryRow(f.ctx, `SELECT q.status='failed' AND l.outcome='failed'
		AND x.state='failed' AND x.operation=$2 AND l.sql_executed=''
		AND NOT (x.pre_state ? 'validation_commit') AND l.id=$3,
		q.failure_detail
		FROM sage.action_queue q JOIN sage.action_log l ON l.id=q.action_log_id
		JOIN sage.execution_attempt x ON x.action_id=l.id WHERE q.id=$1`,
		a.ID, validationDDL, result.ActionLogID).Scan(&held, &detail)
	if err == nil || !stopped() || read != nil || !held ||
		!strings.Contains(strings.ToLower(detail), "stop") ||
		!strings.Contains(strings.ToLower(detail), "review") ||
		strings.Contains(detail, "g7_orders") {
		t.Fatalf("stopped=%v held=%v next=%q result=%+v err=%v read=%v",
			stopped(), held, detail, result, err, read)
	}
}

// Isolate the actual DDL stage. A nested statement can report an unrelated
// 23502 even though the approved scan ran against an entirely clean column.
func TestMigrationValidationNestedNULLDuringScan(t *testing.T) {
	r := validationScan{scanning: true}
	r.target.Schema, r.target.Table, r.before.Column = "public", "g7_orders", "v"
	for _, pg := range []*pgconn.PgError{
		{Code: "23502", SchemaName: "audit", TableName: "g7_orders", ColumnName: "v"},
		{Code: "23502", SchemaName: "public", TableName: "log", ColumnName: "v"},
		{Code: "23502", SchemaName: "public", TableName: "g7_orders", ColumnName: "id"},
		{Code: "23502", SchemaName: "public", TableName: "g7_orders", ColumnName: "v",
			Where: "PL/pgSQL function nested()"},
	} {
		state, err := r.result(wrapDDLError(pg))
		if state != "failed" || err == nil || errors.Is(err, errValidationNulls) {
			t.Errorf("table=%q column=%q state=%q err=%v", pg.TableName, pg.ColumnName, state, err)
		}
	}
}
