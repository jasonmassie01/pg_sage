package executor

import (
	"context"
	"encoding/json"
	"time"
)

// LockReview intentionally excludes the observed SQL and the client's data.
// SQL is only the exact command identity required by ExecuteFinding.
type LockReview struct {
	Database     string    `json:"database"`
	FindingID    int       `json:"finding_id"`
	SQL          string    `json:"sql"`
	Generation   string    `json:"signal_generation"`
	Operation    string    `json:"operation"`
	PID          int       `json:"pid"`
	AppName      string    `json:"app_name"`
	Role         string    `json:"role"`
	State        string    `json:"state"`
	Waiting      int       `json:"waiting"`
	Relation     string    `json:"relation"`
	WaiterPID    int       `json:"waiter_pid"`
	BackendStart time.Time `json:"backend_start"`
	QueryStart   time.Time `json:"query_start"`
}

// ReviewLock never gives authority. Repeating every test in ExecuteFinding
// prevents a copied, forged or stale card from acting on a different wait.
func (e *Executor) ReviewLock(ctx context.Context, db string, id int, gen string) *LockReview {
	if e == nil || db == "" || e.databaseName != db || e.pool == nil || e.signalDB() == nil ||
		!e.ExecutorEnabled() || e.permissions == nil || gen == "" || id <= 0 {
		return nil
	}
	var f manualFinding
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */
 SELECT category,recommended_sql,detail FROM sage.findings
 WHERE id=$1 AND category='lock_chain' AND status='open'
 AND acted_on_at IS NULL AND resolved_at IS NULL AND detail->>'signal_generation'=$2`,
		id, gen).Scan(&f.category, &f.storedSQL, &f.detail)
	if err != nil {
		return nil
	}
	sql := f.storedSQL
	if key, err := e.reviewedSignal(WithReviewedSignalGeneration(ctx, gen), sql, f); err != nil || key != gen {
		return nil
	}
	op, pid, ok := parseBackendSignal(sql)
	if !ok || e.explainOperatorAction(ctx, sql).Decision != PolicyDecisionExecute {
		return nil
	}
	v, err := parseBackendEvidence(f.detail, pid)
	if err != nil || !e.lockStillMatches(ctx, v, op) {
		return nil
	}
	return lockReviewFor(db, id, gen, op, f, v)
}

func lockReviewFor(db string, id int, gen, op string, f manualFinding, v backendSignalEvidence) *LockReview {
	var data struct {
		Waiting  int    `json:"total_blocked"`
		Behind   int    `json:"queued_ddl_waiters"`
		Relation string `json:"locked_relation"`
	}
	if json.Unmarshal(f.detail, &data) != nil {
		return nil
	}
	state := "idle in transaction"
	if op == "cancel" {
		state, data.Waiting = "active", data.Behind
	}
	if data.Waiting <= 0 || v.Witness == nil {
		return nil
	}
	return &LockReview{Database: db, FindingID: id, SQL: f.storedSQL, Generation: gen,
		Operation: op, PID: v.PID, AppName: v.AppName, Role: v.Witness.Role, State: state,
		Waiting: data.Waiting, Relation: data.Relation, WaiterPID: v.Witness.WaiterPID,
		BackendStart: v.BackendStart, QueryStart: v.QueryStart}
}

func (e *Executor) lockStillMatches(ctx context.Context, v backendSignalEvidence, op string) bool {
	args := v.lockArgs(op)
	if args == nil {
		return false
	}
	query := `/* pg_sage executor */ SELECT true` + idleLockSQL
	if op == "cancel" {
		query = `/* pg_sage executor */ SELECT true` + waitingLockSQL
	}
	var matches bool
	return e.signalDB().QueryRow(ctx, query, args...).Scan(&matches) == nil && matches
}
