package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/extstats"
	"github.com/pg-sage/sidecar/internal/pgconf"
	"github.com/pg-sage/sidecar/internal/store"
)

type recoveryEvidence struct {
	Exposure      *exposureProof `json:"exposure_after"`
	Target        effectTarget   `json:"effect_target"`
	StatisticsOID uint32         `json:"created_statistics_oid"`
	Attempt       int64          `json:"execution_attempt_id"`
}

func checkRecoveryAttempt(ctx context.Context, pool *pgxpool.Pool, action int64) error {
	var blocked bool
	err := pool.QueryRow(ctx, `/* pg_sage executor */ SELECT EXISTS (
  SELECT FROM sage.execution_attempt WHERE source_action_id=$1
   AND state IN ('indeterminate','executed_but_unrecorded'))`, action).Scan(&blocked)
	if err != nil {
		return fmt.Errorf("check interrupted recovery: %w", err)
	}
	if blocked {
		return fmt.Errorf("%w: inspect recovery of action %d before retry",
			ErrIndeterminate, action)
	}
	return nil
}

func recoveryContext(ctx context.Context) context.Context {
	// Automatic monitors inherit the forward context, never the authority
	// to reuse its already-settled queue decision.
	q, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	if ok && q.ProposalRef().Kind != "recovery" {
		return context.WithValue(ctx, approvedProposalKey{}, false)
	}
	return ctx
}

func recoverWithAttempt(ctx context.Context, pool *pgxpool.Pool, sql string,
	cfg RollbackMonitorConfig) (string, error) {
	e := &Executor{pool: pool, databaseName: cfg.recoveryDatabase}
	ctx = recoveryContext(ctx)
	check, cancel := context.WithTimeout(ctx, preflightReadTimeout)
	defer cancel()
	effect, run, err := e.prepareRecovery(check, sql, cfg)
	if err != nil {
		return "", fmt.Errorf("recovery refused: %w", err)
	}
	sql = effect.operation
	id, err := e.beginEffect(check, effect)
	if err != nil {
		return "", err
	}
	if run != nil {
		ctx = context.WithValue(ctx, sreStatisticsKey{}, run)
	}
	note, execErr := runRollbackSQL(ctx, pool, sql, cfg)
	if ambiguousExecution(execErr) {
		return "", fmt.Errorf("%w: inspect recovery attempt %d: %w", ErrIndeterminate, id, execErr)
	}
	reason := cfg.recoveryReason
	if reason == "" {
		reason = note
	}
	if isAlterSystem(sql) && cfg.recoveryReason != "" {
		reason += " (" + note + ")"
	}
	if extstats.IsDrop(sql) && !strings.Contains(reason, "ANALYZE") {
		reason += " (created object removed; ANALYZE statistics are not restored)"
	}
	if _, ok := ParseSetColumnStatistics(sql); ok {
		reason += " (restored the target only; planner statistics and plans were not restored)"
	}
	outcome := "rolled_back"
	if execErr != nil {
		outcome, reason = "rollback_failed", "rollback execution failed: "+execErr.Error()
	}
	if cfg.ineffective {
		outcome = "failed"
	}
	if err := e.recordRecovery(ctx, id, effect, outcome, reason, execErr); err != nil {
		return "", err
	}
	return reason, execErr
}

func (e *Executor) prepareRecovery(ctx context.Context, sql string, cfg RollbackMonitorConfig) (
	specialistEffect, *sreStatisticsRun, error) {
	id := cfg.recoveryAction
	s := specialistEffect{kind: "recovery", source: id, operation: sql,
		decision: cfg.recoveryDecision,
		key:      fmt.Sprintf("recovery:%d", id), before: map[string]any{}}
	if err := checkRecoveryAttempt(ctx, e.pool, id); err != nil {
		return s, nil, err
	}
	var forward, stored, outcome string
	var data []byte
	err := e.pool.QueryRow(ctx, `SELECT sql_executed,COALESCE(rollback_sql,''),outcome,
  COALESCE(before_state,'{}'::jsonb) FROM sage.action_log WHERE id=$1`, id).
		Scan(&forward, &stored, &outcome, &data)
	if err != nil {
		return s, nil, err
	}
	scoped, err := scopeHintRollback(ctx, e.pool, id, stored)
	if err != nil {
		return s, nil, err
	}
	if strings.TrimSpace(scoped) != strings.TrimSpace(sql) &&
		restoreSQLForDrop(scoped) != restoreSQLForDrop(sql) {
		return s, nil, ErrRollbackMismatch
	}
	if card, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); ok {
		s.operation, err = checkedRecoverySQL(card, id, forward, scoped)
		if err != nil {
			return s, nil, err
		}
	}
	s.before["source_sql"], s.before["stored_inverse"] = forward, stored
	s.before["source_outcome"] = outcome
	var evidence recoveryEvidence
	if err := json.Unmarshal(data, &evidence); err != nil {
		return s, nil, err
	}
	return e.checkRecoveryEvidence(ctx, s, evidence)
}

// The ledger read under the final attempt can differ from the earlier
// readiness check. Rebind the operation to the decision before locking
// both source rows. A legacy drop runs its exact approved concurrent form.
func checkedRecoverySQL(card store.QueuedAction, id int64,
	forward, inverse string) (string, error) {
	if id <= 0 || card.ProposedSQL == "" {
		return "", ErrRollbackMismatch
	}
	source, restore := restoreQueueActionID(card)
	if restore {
		if source != id || card.ProposalRef().ID != id {
			return "", ErrRollbackMismatch
		}
	} else if reverted, ok := RevertsAction(card); !ok || reverted != id ||
		card.IdentityKey != revertIdentityKey(id) {
		return "", ErrRollbackMismatch
	}
	if restore || isDropActionSQL(forward) {
		if err := matchDropRestore(card.ProposedSQL, inverse, forward); err != nil {
			return "", fmt.Errorf("%w: %w", ErrRollbackMismatch, err)
		}
	} else if card.ProposedSQL != inverse {
		return "", ErrRollbackMismatch
	}
	return card.ProposedSQL, nil
}

func (e *Executor) checkRecoveryEvidence(ctx context.Context, s specialistEffect,
	evidence recoveryEvidence) (specialistEffect, *sreStatisticsRun, error) {
	sql := s.operation
	if err := recoveryGuard(ctx, e.pool, s.source, sql); err != nil {
		return s, nil, err
	}
	target, err := readEffectTarget(ctx, e.pool, sql)
	if err != nil {
		return s, nil, err
	}
	if evidence.Exposure != nil && !reflect.DeepEqual(evidence.Exposure, target.Exposure) {
		return s, nil, errTargetChanged
	}
	if target.Kind != "" {
		s.before["effect_target"] = target
	}
	if isIndexCreation(sql) && evidence.Target.TableOID != 0 &&
		(target.TableOID != evidence.Target.TableOID ||
			target.TableShape != evidence.Target.TableShape) {
		return s, nil, errTargetChanged
	}
	if err := e.captureRecoveryConfig(ctx, sql, s.before); err != nil {
		return s, nil, err
	}
	forward, _ := s.before["source_sql"].(string)
	run, err := evidence.statisticsRecovery(ctx, forward, sql, target)
	return s, run, err
}

func (e *Executor) captureRecoveryConfig(ctx context.Context, sql string,
	before map[string]any) error {
	c, err := e.prepareConfigChange(ctx, sql)
	if errors.Is(err, ErrConfigPendingChange) {
		// Undoing a change that waits for a restart is this recovery's
		// purpose: recoveryGuard bound the pending value to the forward.
		// The recovery needs no inverse of its own, only the evidence.
		c, err = e.pendingRecoveryChange(ctx, sql)
	}
	if err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	c.record(before)
	return recordConfigIdentity(ctx, e.pool, sql, before)
}

// pendingRecoveryChange is the evidence of an ALTER SYSTEM recovery whose
// setting has a change pending restart: the setting as it reads now.
func (e *Executor) pendingRecoveryChange(ctx context.Context, sql string) (
	*configChange, error) {
	stmt, ok := pgconf.ParseAlterSystem(sql)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrConfigPendingChange, sql)
	}
	prior, err := readSettingRow(ctx, e.pool, stmt.Name)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConfigPrior, err)
	}
	return &configChange{sql: sql, kind: configKindGUC, guc: stmt, priorGUC: prior}, nil
}

func (p recoveryEvidence) statisticsRecovery(ctx context.Context, forward, sql string,
	actual effectTarget) (*sreStatisticsRun, error) {
	r := statisticsRun(ctx)
	if !extstats.IsDrop(sql) {
		return nil, nil
	}
	c, err := extstats.ParseCreate(forward)
	if err != nil || !extstats.Undoes(c, sql) {
		return nil, ErrRollbackMismatch
	}
	if p.Target.Statistics == nil || p.StatisticsOID == 0 {
		if r != nil && r.Rollback && r.ObjectOID == actual.ObjectOID {
			return r, nil
		}
		return nil, fmt.Errorf("%w: missing statistics ownership evidence", errTargetChanged)
	}
	if actual.ObjectOID != p.StatisticsOID || actual.TableOID != p.Target.TableOID {
		return nil, errTargetChanged
	}
	if r != nil && r.Rollback {
		if r.ObjectOID != p.StatisticsOID || !reflect.DeepEqual(*p.Target.Statistics, r.Target) {
			return nil, errTargetChanged
		}
		return r, nil
	}
	return &sreStatisticsRun{Target: *p.Target.Statistics, SQL: forward, ObjectOID: p.StatisticsOID,
		Rollback: true}, nil
}

// Only retry database-confirmed transaction aborts. Never retry the
// inverse or a COMMIT with an ambiguous outcome.
func (e *Executor) recordRecovery(ctx context.Context, id int64, s specialistEffect,
	outcome, reason string, execErr error) error {
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var err error
	for n := 0; n < outcomeWriteAttempts; n++ {
		err = pgx.BeginTxFunc(clean, e.controlDB(), readCommitted, func(tx pgx.Tx) error {
			tag, err := tx.Exec(clean, `/* pg_sage executor */ UPDATE sage.action_log
    SET outcome=$1,rollback_reason=$2,measured_at=now()
    WHERE id=$3 AND outcome=$4 AND rollback_sql=$5 AND sql_executed=$6`,
				outcome, reason, s.source, s.before["source_outcome"], s.before["stored_inverse"],
				s.before["source_sql"])
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errTargetChanged
			}
			if s.replacement != nil {
				if err := recordReplaceUndo(clean, tx, id, s, execErr); err != nil {
					return err
				}
			} else if err := settleAttempt(clean, tx, id, s.source, execErr); err != nil {
				return err
			}
			if execErr != nil {
				return nil
			}
			return settleQueuedDecision(clean, tx, s.source)
		})
		if err == nil {
			countActionOutcome(clean, e.pool, s.source, outcome)
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || ambiguousExecution(err) || n+1 >= outcomeWriteAttempts {
			break
		}
		select {
		case <-clean.Done():
			return fmt.Errorf("%w: recovery attempt %d: %w", ErrIndeterminate, id, err)
		case <-time.After(outcomeWriteBackoff << n):
		}
	}
	if execErr != nil {
		return fmt.Errorf("%w: record failed recovery %d: %w", ErrIndeterminate, id, err)
	}
	return e.unrecorded(clean, id, err)
}
