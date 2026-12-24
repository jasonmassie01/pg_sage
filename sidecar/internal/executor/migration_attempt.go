package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MigrationStep carries an already authorized, forward-fix-only expand step.
// Clone rehearsals have separate receipts and never use this production path.
type MigrationStep struct {
	DatabaseID                      *int64
	DecisionID                      int64
	Evidence, SourceHash, Kind, SQL string
	TopLevel                        bool
	Statement, Lock                 time.Duration
}

func ApplyMigration(ctx context.Context, pool *pgxpool.Pool, s MigrationStep) error {
	if pool == nil || s.Kind == "" || s.Lock <= 0 || s.Statement <= 0 {
		return errors.New("migration requires a pool, step kind and positive timeouts")
	}
	e := &Executor{pool: pool}
	before := map[string]any{"source_hash": s.SourceHash, "evidence_id": s.Evidence,
		"step_kind": s.Kind, "database_id": s.DatabaseID, "top_level": s.TopLevel,
		"recovery": "forward_fix_only"}
	id, err := e.beginEffect(ctx, specialistEffect{kind: "migration", decision: s.DecisionID,
		operation: s.SQL, before: before})
	if err != nil {
		return err
	}
	opts := []DDLOption{WithLockTimeout(max(1, int(s.Lock.Milliseconds()))),
		WithActionTag(s.DecisionID)}
	var effect error
	if s.TopLevel {
		run := remnantRun{pool: pool, timeout: s.Statement, dropTimeout: s.Statement, opts: opts}
		var cleanup *remnantCleanup
		cleanup, effect = run.exec(ctx, s.SQL)
		recordRemnantCleanup(before, cleanup)
		// PostgreSQL may leave an invalid index even after reporting an error.
		if effect != nil && !topLevelLeftNothing(ctx, pool, s.SQL, effect, cleanup) {
			return fmt.Errorf("%w: inspect top-level migration %d; an INVALID index of the "+
				"step may remain: %w", ErrIndeterminate, id, effect)
		}
	} else {
		effect = ExecInTransaction(ctx, pool, s.SQL, s.Statement, opts...)
	}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.settleMigration(clean, e, before, effect)
}

// topLevelLeftNothing reports a failed top-level step that provably left
// nothing behind, so its attempt can settle as failed and an identical
// retry run: the remnant handler dropped the build's own INVALID index or
// found none, or a build that could not be bound left no index of its
// name. An ambiguous error, or anything else, stays for an operator.
func topLevelLeftNothing(ctx context.Context, pool *pgxpool.Pool, sql string, effect error,
	cleanup *remnantCleanup) bool {
	if ambiguousExecution(effect) || cleanup == nil {
		return false
	}
	switch cleanup.Outcome {
	case remnantDropped, remnantNothingToDrop, remnantGone:
		return true
	case remnantUnbound:
		return buildNameAbsent(ctx, pool, sql)
	}
	return false
}

// buildNameAbsent reports that a CREATE INDEX's schema-qualified name does
// not exist: a build that failed without registering it left nothing.
func buildNameAbsent(ctx context.Context, pool *pgxpool.Pool, sql string) bool {
	schema, _, _, _, ok := createIndexOn(sql)
	name := createIndexIdentifier(sql)
	if !ok || schema == "" || name == "" {
		return false
	}
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), remnantStateTimeout)
	defer cancel()
	var absent bool
	err := pool.QueryRow(read, `/* pg_sage executor */ SELECT
  pg_catalog.to_regclass($1) IS NULL`, pgx.Identifier{schema, name}.Sanitize()).Scan(&absent)
	return err == nil && absent
}

func (s MigrationStep) settleMigration(ctx context.Context, e *Executor, before map[string]any,
	effect error) error {
	raw, err := json.Marshal(before)
	if err != nil {
		return fmt.Errorf("%w: encode migration evidence: %w", ErrIndeterminate, err)
	}
	_, err = e.recordWithAttempt(ctx, before, nil, effect, func(w actionLogWriter) (int64, error) {
		var id int64
		err := w.QueryRow(ctx, `/* pg_sage executor */ INSERT INTO sage.action_log
   (action_type,sql_executed,before_state,outcome,decision_id,database_id)
   VALUES ('online_migration',$1,$2,$3,nullif($4::bigint,0),$5) RETURNING id`,
			s.SQL, raw, actionOutcome(effect), s.DecisionID, s.DatabaseID).Scan(&id)
		return id, err
	})
	if err == nil {
		RecordPoolOutcome(e.pool, "online_migration", actionOutcome(effect))
	}
	return errors.Join(effect, err)
}
