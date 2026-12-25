package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/tuner"
)

var errHintRestoreReview = errors.New(
	"restoring a retired hint can slow queries. Review the recorded change first")

func captureRetirement(sql, undo string, detail, before map[string]any) error {
	if ActionTypeForSQL(sql) != "retire_query_hint" {
		return nil
	}
	data, err := json.Marshal(detail["retire_guard"])
	if err != nil {
		return fmt.Errorf("read retirement evidence: %w", err)
	}
	r, err := retirementEvidence(sql, undo, data)
	if err != nil {
		return err
	}
	if before == nil {
		return errTargetChanged
	}
	before["retire_guard"] = r
	return nil
}

func retirementEvidence(sql, undo string, data []byte) (tuner.Retirement, error) {
	var r tuner.Retirement
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("decode retired hint: %w", err)
	}
	if r.QueryID == 0 || r.Record <= 0 || r.Hint == "" || r.Revision == "" || r.Installed == "" ||
		(r.Status != "broken" && r.Status != "retired") ||
		sql != tuner.BuildDeleteSQL(r.QueryID, r.Hint) ||
		undo != tuner.BuildInsertSQL(r.QueryID, r.Hint) {
		return r, ErrFindingUndo
	}
	return r, nil
}

// Both removal and the explicitly reviewed inverse use the same metadata
// revision. A newly written row, even one with identical text, is distinct.
func retirementGuard(r tuner.Retirement, restore bool) DDLOption {
	return func(o *ddlOpts) {
		o.before = func(ctx context.Context, tx pgx.Tx) error {
			if restore && r.Status != "retired" {
				return errors.New("a broken hint needs a fresh comparison and proposal")
			}
			if err := lockRetiredHint(ctx, tx, r); err != nil {
				return err
			}
			if restore {
				return nil
			} // the unique key refuses an intervening installation
			var version string
			err := tx.QueryRow(ctx, `SELECT xmin::text||':'||ctid::text FROM hint_plan.hints
 WHERE query_id=$1 AND application_name='' AND hints=$2 FOR UPDATE`,
				r.QueryID, r.Hint).Scan(&version)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("lock installed hint: %w", err)
			}
			if version != r.Installed {
				return errTargetChanged
			}
			return nil
		}
		o.after = func(ctx context.Context, tx pgx.Tx) error {
			var found bool
			err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM hint_plan.hints
 WHERE query_id=$1 AND application_name='' AND hints=$2)`, r.QueryID, r.Hint).Scan(&found)
			if err != nil {
				return fmt.Errorf("check installed hint: %w", err)
			}
			if found != restore {
				return errTargetChanged
			}
			if !restore {
				return nil
			}
			tag, err := tx.Exec(ctx, `UPDATE sage.query_hints SET status='active'
 WHERE id=$1 AND status='retired' AND xmin::text=$2`, r.Record, r.Revision)
			if err != nil {
				return fmt.Errorf("restore hint record: %w", err)
			}
			if tag.RowsAffected() != 1 {
				return errTargetChanged
			}
			return nil
		}
	}
}

func lockRetiredHint(ctx context.Context, tx pgx.Tx, r tuner.Retirement) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT q.id FROM sage.query_hints q
 WHERE q.id=$1 AND q.queryid=$2 AND q.hint_text=$3 AND q.status=$4 AND q.xmin::text=$5
 AND NOT EXISTS(SELECT FROM sage.query_hints n WHERE n.queryid=q.queryid
 AND (n.id>q.id OR n.status IN ('active','dormant','proposed'))) FOR UPDATE`,
		r.Record, r.QueryID, r.Hint, r.Status, r.Revision).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return errTargetChanged
	}
	if err != nil {
		return fmt.Errorf("lock retired hint: %w", err)
	}
	return nil
}

func scopedHintRestore(ctx context.Context, pool *pgxpool.Pool, id int64, undo string) (
	tuner.Retirement, error) {
	gate := operatorReviewFrom(ctx)
	if gate == nil || gate.ID != id || gate.Reverse != undo || pool == nil {
		return tuner.Retirement{}, errHintRestoreReview
	}
	var data []byte
	err := pool.QueryRow(ctx, `SELECT before_state->'retire_guard' FROM sage.action_log
 WHERE id=$1 AND sql_executed=$2 AND rollback_sql=$3 AND executed_at=$4`,
		id, gate.SQL, undo, gate.At).Scan(&data)
	if err != nil {
		return tuner.Retirement{}, fmt.Errorf("read reviewed hint: %w", err)
	}
	r, err := retirementEvidence(gate.SQL, undo, data)
	if err != nil {
		return r, err
	}
	if r.Status != "retired" {
		return r, errors.New("a broken hint needs a fresh comparison and proposal")
	}
	return r, nil
}

func (e *Executor) removeHint(ctx context.Context, sql string, before map[string]any,
	lock DDLOption) error {
	r, ok := before["retire_guard"].(tuner.Retirement)
	if !ok || sql != tuner.BuildDeleteSQL(r.QueryID, r.Hint) {
		return errTargetChanged
	}
	return ExecInTransaction(ctx, e.actionDB(), sql, e.ddlTimeoutFor(sql), lock,
		retirementGuard(r, false))
}
