package executor

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

// Persist the backend incarnation before sending CREATE and the watched
// object as soon as PostgreSQL publishes it. A name is never proof of identity.
func (e *Executor) watchApprovedBuild(ctx context.Context, r *remnantRun, state map[string]any) {
	id, ok := state[attemptKey].(int64)
	if !ok || !store.OwnsChange(ctx) {
		return
	}
	r.onStart = func(pid uint32) { e.recordBuildEvidence(ctx, id, approvalBackendSQL, int64(pid)) }
	r.onCapture = func(oid int64) { e.recordBuildEvidence(ctx, id, approvalObjectSQL, oid) }
}

func (e *Executor) recordBuildEvidence(ctx context.Context, id int64, sql string, value int64) {
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	tag, err := e.controlDB().Exec(save, sql, id, value)
	if err != nil || tag.RowsAffected() != 1 {
		e.logFn("executor", "cannot confirm build identity for attempt %d, rows %d: %v",
			id, tag.RowsAffected(), err)
	}
}

const approvalBackendSQL = `/* pg_sage executor */ UPDATE sage.execution_attempt x
 SET pre_state=x.pre_state||jsonb_build_object('build_pid',p.pid,
 'build_start',extract(epoch FROM p.backend_start)::text)
 FROM pg_catalog.pg_stat_activity p
 WHERE x.id=$1 AND x.state='indeterminate' AND p.pid=$2 AND p.datname=current_database()
 AND p.backend_start IS NOT NULL`

const approvalObjectSQL = `/* pg_sage executor */ UPDATE sage.execution_attempt x
 SET pre_state=x.pre_state||jsonb_build_object('build_oid',i.indexrelid::bigint,
 'build_table',i.indrelid::bigint,'build_absent',true)
 FROM pg_catalog.pg_index i
 WHERE x.id=$1 AND x.state='indeterminate' AND i.indexrelid=$2::oid`
