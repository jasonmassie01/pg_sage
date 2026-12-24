package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// An active backend wins over a stale heartbeat. If its identity was never
// observed, allow the entire action and recording budget before quarantine.
const staleChangeSQL = `/* pg_sage executor */ SELECT q.id,q.heartbeat_at,q.worker,
 COALESCE(x.id,0), COALESCE(x.pre_state,'{}'::jsonb), COALESCE(x.decision_id,0),
 COALESCE(x.recommendation_id,0), COALESCE(x.revision,0),
 COALESCE(x.content_hash,''), COALESCE(x.claim_number,0)
 FROM sage.action_queue q
 LEFT JOIN LATERAL (SELECT * FROM sage.execution_attempt a WHERE a.finding_id=q.finding_id
  AND a.operation=q.proposed_sql AND a.pre_state->'proposal'->>'queue_id'=q.id::text
  ORDER BY a.id DESC LIMIT 1) x ON TRUE
 WHERE q.status='approved' AND q.worker<>''
 AND q.heartbeat_at<clock_timestamp()-$2::interval
 AND ((x.pre_state->>'build_start'<>'' AND x.pre_state->>'build_pid' ~ '^[1-9][0-9]*$')
  OR (q.heartbeat_at<clock_timestamp()-interval '5 minutes'
   AND ((x.id IS NULL AND COALESCE(q.identity_key,'')='')
    OR q.heartbeat_at<clock_timestamp()-$1::interval)))
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_stat_activity p
  WHERE p.pid<>pg_backend_pid() AND p.pid::text=x.pre_state->>'build_pid' AND
  (p.backend_start IS NULL OR
   (extract(epoch FROM p.backend_start)::text=x.pre_state->>'build_start'
    AND p.state IS DISTINCT FROM 'idle')))
 ORDER BY q.heartbeat_at LIMIT 8`

type orphanChange struct {
	queue    int
	beat     time.Time
	owner    string
	attempt  int64
	raw      []byte
	decision int64
	claim    recommendation.Claim
}

// HasOpenChanges bounds startup reconciliation to databases with an
// unfinished approval. The normal executor cycle also recovers lost receipts.
func (e *Executor) HasOpenChanges(ctx context.Context) (bool, error) {
	if e == nil || e.controlDB() == nil {
		return false, nil
	}
	read, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var pending bool
	err := e.controlDB().QueryRow(read, `/* pg_sage executor */ SELECT EXISTS(
 SELECT FROM sage.action_queue WHERE status='approved' AND worker<>'' AND holds_change_slot)`).
		Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("check interrupted approvals: %w", err)
	}
	return pending, nil
}

func (e *Executor) RecoverChanges(ctx context.Context) (int, error) {
	if e == nil || e.controlDB() == nil {
		return 0, nil
	}
	pool := e.controlDB()
	rows, err := pool.Query(ctx, staleChangeSQL,
		2*e.maxApplyTimeout()+5*time.Minute, store.ChangeGrace)
	if err != nil {
		return 0, fmt.Errorf("read interrupted approvals: %w", err)
	}
	var items []orphanChange
	for rows.Next() {
		var r orphanChange
		if err = rows.Scan(&r.queue, &r.beat, &r.owner, &r.attempt, &r.raw, &r.decision,
			&r.claim.ID, &r.claim.Revision, &r.claim.ContentHash, &r.claim.Attempt); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, r)
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	var failures error
	for _, r := range items {
		done, err := e.recoverChange(store.WithChangeOwner(ctx), r)
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("approval %d: %w", r.queue, err))
		}
		if done {
			n++
		}
	}
	return n, failures
}

type watchedBuild struct {
	Proposal store.ProposalRef `json:"proposal"`
	OID      int64             `json:"build_oid"`
	Table    int64             `json:"build_table"`
	Absent   bool              `json:"build_absent"`
}

func (e *Executor) recoverChange(ctx context.Context, r orphanChange) (bool, error) {
	s := store.NewActionStore(e.controlDB())
	q, err := s.GetByID(ctx, r.queue)
	if err != nil {
		return false, err
	}
	var build watchedBuild
	if err = json.Unmarshal(r.raw, &build); err != nil {
		return false, err
	}
	finish := store.KeepChangeActive(ctx)
	defer finish()
	ok, err := s.ReclaimChange(ctx, q.ID, r.beat, r.owner)
	if err != nil || !ok {
		return false, err
	}
	if r.attempt != 0 && build.OID > 0 && build.Table > 0 && q.DecidedBy != nil &&
		build.Proposal == q.ProposalRef() && isConcurrentCreateIndex(q.ProposedSQL) {
		proven, err := e.recoverBuild(ctx, *q, r, build)
		if proven || err != nil {
			return proven, err
		}
	}
	err = s.CompleteChange(ctx, r.queue, 0, "", "indeterminate", ErrIndeterminate)
	return err == nil, err
}

// Only attest the originally observed valid index on the originally observed
// table. A rename, new OID or different definition requires inspection.
func (e *Executor) recoverBuild(ctx context.Context, a store.QueuedAction, r orphanChange,
	b watchedBuild) (bool, error) {
	schema, table, name, conditional, ok := parsedIndex(a.ProposedSQL)
	if !ok || schema == "" || name == "" || conditional {
		return false, nil
	}
	index := pgx.Identifier{schema, name}.Sanitize()
	var before map[string]any
	if err := json.Unmarshal(r.raw, &before); err != nil {
		return false, err
	}
	before[attemptKey] = r.attempt
	known, cause := e.recoveredIndex(ctx, a, b, index,
		pgx.Identifier{schema, table}.Sanitize(), before)
	if !known {
		return false, cause
	}
	ctx = context.WithValue(ctx, approvedProposalKey{}, a)
	ctx = context.WithValue(ctx, verifiedReceiptKey{}, r.attempt)
	var claim *recommendation.Claim
	if r.claim.ID > 0 {
		claim = &r.claim
	}
	id, err := e.recordManualAction(ctx, a.FindingID, a.ProposedSQL, a.RollbackSQL, before, cause,
		a.DecidedBy, r.decision, claim)
	if err != nil {
		return false, err
	}
	if cause == nil {
		e.finishManualAction(ctx, id, a.ProposedSQL, a.RollbackSQL)
	}
	return true, nil
}
