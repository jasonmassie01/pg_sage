package executor

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/backendguard"
)

// The review and the approved statement read the same session, role and
// exact downstream wait. A PID does not establish either session's identity.
const witnessedLockSQL = `
 FROM pg_catalog.pg_stat_activity a JOIN pg_catalog.pg_roles r ON r.oid=a.usesysid
 WHERE a.pid=$1 AND a.pid<>pg_catalog.pg_backend_pid()
 AND a.query_start = $2 AND COALESCE(a.query_id,0)=$3
 AND a.application_name = $4 AND LEFT(a.query, 200) = $5
 AND a.usesysid=$12 AND a.usename=$13 AND a.datid=$14
 AND (pg_catalog.pg_has_role(a.usesysid,'USAGE')
   OR pg_catalog.pg_has_role('pg_signal_backend','USAGE'))
 AND NOT (r.rolreplication OR r.rolcreaterole OR r.rolbypassrls)
 AND EXISTS (
 SELECT FROM pg_catalog.pg_stat_activity w
 WHERE w.pid=$9 AND w.backend_start=$10 AND w.query_start=$11
 AND w.datname=current_database() AND w.wait_event_type='Lock'
 AND w.backend_type='client backend' AND w.application_name NOT ILIKE '%pg_sage%'
 AND a.pid=ANY(pg_catalog.pg_blocking_pids(w.pid))
 AND EXISTS (SELECT FROM pg_catalog.pg_locks l WHERE l.pid=w.pid
 AND NOT l.granted AND l.locktype<>'advisory' AND l.waitstart=$15
 AND l.waitstart<=clock_timestamp()-interval '60 seconds'))
 ` + backendguard.TerminatePredicate + protectedBackendPredicate

// Never end a reader to allow a waiting exclusive change to take over.
const idleLockSQL = witnessedLockSQL + `
 AND a.state='idle in transaction' AND a.state_change=$7 AND a.xact_start=$8
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_locks l
 WHERE NOT l.granted AND l.locktype='relation' AND l.mode IN
 ('ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock')
 AND a.pid=ANY(pg_catalog.pg_blocking_pids(l.pid)))`

const waitingLockSQL = witnessedLockSQL + `
 AND a.state='active' AND a.wait_event_type='Lock' AND a.query ~* '^\s*ALTER\s+TABLE\s+'
 AND EXISTS(SELECT FROM pg_catalog.pg_stat_activity reader
 WHERE reader.datid=a.datid AND reader.pid=$7 AND reader.backend_start=$8
 AND reader.pid=ANY(pg_catalog.pg_blocking_pids(a.pid)))
 AND EXISTS(SELECT FROM pg_catalog.pg_locks d WHERE d.pid=a.pid AND NOT d.granted
 AND d.locktype='relation' AND d.mode='AccessExclusiveLock' AND d.relation=$16
 AND d.waitstart=$17 AND d.waitstart<=clock_timestamp()-interval '60 seconds')`

const terminateIdleBackendSQL = `/* pg_sage executor */
SELECT pg_catalog.pg_terminate_backend(a.pid)` + idleLockSQL
const cancelWaitingBackendSQL = `/* pg_sage executor */
SELECT pg_catalog.pg_cancel_backend(a.pid)` + waitingLockSQL

func (v backendSignalEvidence) lockArgs(op string) []any {
	w := v.Witness
	if !w.Valid(v.PID, op) {
		return nil
	}
	args := []any{v.PID, v.QueryStart, v.QueryID, v.AppName, v.Query, v.BackendStart,
		w.ReaderPID, w.ReaderStart, w.WaiterPID, w.WaiterStart, w.WaiterQuery,
		w.RoleID, w.Role, w.DatabaseID, w.WaitSince}
	if op == "cancel" && v.Idle == nil {
		return append(args, w.Relation, w.LockSince)
	}
	i := v.Idle
	if op != "terminate" || !i.Valid(v.PID, v.BackendStart, v.QueryStart) ||
		i.WaiterPID != w.WaiterPID || !i.WaiterStart.Equal(w.WaiterStart) {
		return nil
	}
	args[6], args[7] = i.StateChange, i.TransactionStart
	return args
}

func (e *Executor) endIdleBlock(ctx context.Context, v backendSignalEvidence) error {
	args := v.lockArgs("terminate")
	if args == nil {
		return ErrBackendEvidenceStale
	}
	var sent bool
	err := e.signalDB().QueryRow(ctx, terminateIdleBackendSQL, args...).Scan(&sent)
	return lockSignalResult(sent, err)
}

func (e *Executor) cancelWaitingChange(ctx context.Context, v backendSignalEvidence) error {
	args := v.lockArgs("cancel")
	if args == nil {
		return ErrBackendEvidenceStale
	}
	var sent bool
	err := e.signalDB().QueryRow(ctx, cancelWaitingBackendSQL, args...).Scan(&sent)
	return lockSignalResult(sent, err)
}

func lockSignalResult(sent bool, err error) error {
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !sent {
		return ErrBackendEvidenceStale
	}
	if err != nil {
		return fmt.Errorf("signaling the reviewed lock holder: %w", err)
	}
	return nil
}
