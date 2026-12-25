package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Snapshot the current action while the specialized authorizer holds the
// operation. A final FOR SHARE compares all three fields before the fence.
func (e *Executor) indexRecovery(ctx context.Context, id, decision int64, sql string,
	target effectTarget) (specialistEffect, error) {
	var forward, inverse, status string
	s := specialistEffect{kind: "recovery", source: id, decision: decision,
		key: fmt.Sprintf("recovery:%d", id), operation: sql}
	err := e.pool.QueryRow(ctx, `SELECT sql_executed,rollback_sql,outcome
  FROM sage.action_log WHERE id=$1`, id).Scan(&forward, &inverse, &status)
	if err != nil {
		return s, fmt.Errorf("read source index action: %w", err)
	}
	if status == "rolled_back" {
		return s, errTargetChanged
	}
	s.before = map[string]any{"source_sql": forward, "stored_inverse": inverse,
		"source_outcome": status, "effect_target": target}
	return s, nil
}

func (e *Executor) recordedIndexRecovery(ctx context.Context, s specialistEffect,
	reason string, keepNew bool, run func() error) error {
	ctx = recoveryContext(ctx)
	id, err := e.beginEffect(ctx, s)
	if err != nil {
		return err
	}
	return e.runIndexRecovery(ctx, s, id, reason, keepNew, run)
}

// runIndexRecovery runs an index recovery under its open attempt id and
// records the outcome on the source action and the attempt.
func (e *Executor) runIndexRecovery(ctx context.Context, s specialistEffect, id int64,
	reason string, keepNew bool, run func() error) error {
	outcome := "rolled_back"
	if keepNew {
		prior, ok := s.before["source_outcome"].(string)
		if !ok || prior == "" {
			return fmt.Errorf("%w: original outcome missing for index recovery %d",
				errTargetChanged, id)
		}
		outcome = prior
	}
	execErr := run()
	if (ambiguousExecution(execErr) || needsReconciliation(execErr)) &&
		!e.confirmAbortedDrop(ctx, s, execErr) {
		return fmt.Errorf("%w: inspect index recovery %d: %w", ErrIndeterminate, id, execErr)
	}
	if execErr != nil {
		outcome, reason = "rollback_failed", execErr.Error()
	}
	if err := e.recordRecovery(ctx, id, s, outcome, reason, execErr); err != nil {
		return err
	}
	if execErr != nil && s.replacement != nil {
		s.replacement.State = replaceRollbackFailed // already committed with the attempt
	}
	return execErr
}

// A terminated PostgreSQL backend cannot still be running the DROP. If its
// full, valid source index remains, no irreversible phase ran. Only then
// allow the verifier to make a fresh decision and retry the same inverse.
func (e *Executor) confirmAbortedDrop(ctx context.Context, s specialistEffect, cause error) bool {
	var pgErr interface{ SQLState() string }
	if !errors.As(cause, &pgErr) || pgErr.SQLState() != "57P01" || !isDropActionSQL(s.operation) {
		return false
	}
	prior, ok := s.before["effect_target"].(effectTarget)
	if !ok || !prior.Present || prior.ObjectOID == 0 {
		return false
	}
	inspect, cancel := context.WithTimeout(context.WithoutCancel(ctx), preflightReadTimeout)
	defer cancel()
	current, err := readIndexTarget(inspect, e.pool, s.operation)
	if err != nil || current.digest() != prior.digest() {
		return false
	}
	var valid bool
	err = e.pool.QueryRow(inspect, `SELECT indisvalid AND indisready AND indislive
 FROM pg_catalog.pg_index WHERE indexrelid=$1`, current.ObjectOID).Scan(&valid)
	return err == nil && valid
}

func (e *Executor) verifiedRecovery(ctx context.Context, id, decision int64, drop string) (
	specialistEffect, error) {
	t, err := readIndexTarget(ctx, e.pool, drop)
	if err != nil {
		return specialistEffect{}, err
	}
	s, err := e.indexRecovery(ctx, id, decision, drop, t)
	if err != nil {
		return s, err
	}
	stored, ok := s.before["stored_inverse"].(string)
	if !ok || stored == "" {
		return s, ErrRollbackMismatch
	}
	old, err := e.loadCreatedIndexIdentity(ctx, id)
	if err != nil {
		return s, err
	}
	if s.before["source_outcome"] == "rolling_back" || !t.Present ||
		int64(t.ObjectOID) != old.OID || old.Name != t.Object ||
		old.Shape != "" && old.Shape != t.ObjectShape {
		return s, errTargetChanged
	}
	expected, ok := droppedIndexTarget(stored)
	if !ok || !sameRelation(old.Name, expected) {
		return s, ErrRollbackMismatch
	}
	return s, nil
}

func (e *Executor) undoReplaceRecorded(ctx context.Context, r *indexReplaceRecord, keepNew bool,
	d ActionPolicyDecision, reason string) error {
	// If no final action exists, the durable forward attempt still owns
	// cleanup of its uncommitted pair. Do not create a new approval.
	if r.ActionLogID <= 0 {
		return e.undoSteps(ctx, r, keepNew, d)
	}
	s, err := e.replaceRecoveryEffect(ctx, r, keepNew, d)
	if err != nil {
		return err
	}
	run := func() error { return e.undoSteps(ctx, r, keepNew, d) }
	id, unrecorded, err := e.openReplaceRecovery(ctx, s)
	if err != nil {
		return err
	}
	if id == 0 {
		return e.recordedIndexRecovery(ctx, s, reason, keepNew, run)
	}
	if unrecorded {
		return e.confirmReplaceUndo(ctx, s, id, keepNew, reason)
	}
	e.logFn("executor", "action %d: continuing the interrupted undo under recovery attempt %d",
		r.ActionLogID, id)
	s.before[attemptKey] = id
	return e.runIndexRecovery(recoveryContext(ctx), s, id, reason, keepNew, run)
}

// openReplaceRecovery finds the recovery attempt a crashed undo left open.
// Its steps are catalog-driven and idempotent, so the same undo continues
// under it; the table lease held by Apply keeps a second resumer out. An
// open attempt for anything else still refuses the undo.
func (e *Executor) openReplaceRecovery(ctx context.Context,
	s specialistEffect) (int64, bool, error) {
	var id int64
	var op, state string
	var raw []byte
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */ SELECT id,operation,pre_state,state
  FROM sage.execution_attempt
  WHERE database_name=COALESCE(NULLIF($1,''),current_database()) AND idempotency_key=$2
   AND effect_kind='recovery' AND source_action_id=$3
   AND state IN ('indeterminate','executed_but_unrecorded')`,
		e.databaseName, s.key, s.source).Scan(&id, &op, &raw, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the open recovery of action %d: %w", s.source, err)
	}
	var prior struct {
		Source   string       `json:"source_sql"`
		Inverse  string       `json:"stored_inverse"`
		Outcome  string       `json:"source_outcome"`
		Original effectTarget `json:"original_index"`
	}
	if err := json.Unmarshal(raw, &prior); err != nil {
		return 0, false, fmt.Errorf("decode recovery attempt %d: %w", id, err)
	}
	now, _ := s.before["original_index"].(effectTarget)
	if op != s.operation || prior.Source != s.before["source_sql"] ||
		prior.Inverse != s.before["stored_inverse"] ||
		prior.Outcome != s.before["source_outcome"] || prior.Original.Kind != now.Kind ||
		prior.Original.Object != now.Object || prior.Original.TableOID != now.TableOID ||
		prior.Original.DatabaseOID != now.DatabaseOID {
		return 0, false, fmt.Errorf("%w: open recovery attempt %d is not this undo; inspect it",
			ErrIndeterminate, id)
	}
	return id, state == "executed_but_unrecorded", nil
}

// replaceRecoveryEffect is the recovery attempt of a replacement's undo:
// the inverse (or the soft drop's re-create) bound to the recorded action.
func (e *Executor) replaceRecoveryEffect(ctx context.Context, r *indexReplaceRecord,
	keepNew bool, d ActionPolicyDecision) (specialistEffect, error) {
	t, err := readIndexTarget(ctx, e.pool, r.Plan.DropNewSQL)
	if err != nil {
		return specialistEffect{}, err
	}
	old, err := readIndexTarget(ctx, e.pool, r.Plan.RecreateSQL)
	if err != nil {
		return specialistEffect{}, err
	}
	// A valid index under the old name must be the approved one. An INVALID
	// one is left to undoSteps, which drops only the re-create it recorded.
	c, err := e.replaceCatalogView(ctx, r.Plan)
	if err != nil {
		return specialistEffect{}, err
	}
	if c.OldValid {
		if err := e.requireOriginalDefinition(ctx, r); err != nil {
			return specialistEffect{}, err
		}
	}
	sql := r.rollbackSQL()
	if keepNew {
		sql = r.Plan.RecreateSQL
	}
	s, err := e.indexRecovery(ctx, r.ActionLogID, d.DecisionID, sql, t)
	if err != nil {
		return s, err
	}
	if s.before["stored_inverse"] != r.rollbackSQL() || s.before["source_sql"] != r.pairSQL() {
		return s, ErrRollbackMismatch
	}
	var original uint32
	err = e.pool.QueryRow(ctx, `SELECT
  COALESCE((before_state->'effect_target'->>'table_oid')::oid,0)
  FROM sage.action_log WHERE id=$1`, r.ActionLogID).Scan(&original)
	if err != nil {
		return s, err
	}
	if original != 0 && old.TableOID != original {
		return s, ErrReplaceIdentityChanged
	}
	s.before["original_index"] = old
	s.replacement = r
	return s, nil
}

func (e *Executor) requireOriginalDefinition(ctx context.Context, r *indexReplaceRecord) error {
	var def string
	err := queryRowPinned(ctx, e.pool, `SELECT pg_catalog.pg_get_indexdef(indexrelid)
  FROM pg_catalog.pg_index WHERE indexrelid=pg_catalog.to_regclass($1)
  AND indrelid=pg_catalog.to_regclass($2) AND indisvalid AND indisready`,
		[]any{r.Plan.OldIndex, r.Plan.Table}, &def)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err != nil || !sameDefinition(def, r.OldDefinition) {
		return fmt.Errorf("%w: original name no longer identifies the approved definition",
			ErrReplaceIdentityChanged)
	}
	return nil
}
