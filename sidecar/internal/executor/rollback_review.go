package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/change"
)

// ErrRollbackChanged means that the operator must inspect the current execution again.
var ErrRollbackChanged = errors.New("execution changed, review rollback again")

// RollbackReview identifies the database-local execution the operator reviewed.
// It is loaded from storage. The client never supplies SQL for execution.
type RollbackReview struct {
	ID      int64
	At      time.Time
	Kind    string
	Finding *int64
	SQL     string
	Reverse string
	Outcome string
	Reason  string
}

func (r RollbackReview) Valid() bool {
	if r.ID < 1 || r.At.IsZero() || strings.TrimSpace(r.Kind) == "" ||
		strings.TrimSpace(r.SQL) == "" || strings.TrimSpace(r.Reverse) == "" ||
		(r.Finding != nil && *r.Finding < 1) {
		return false
	}
	return change.FromAction(r.Outcome, "").CanUndo() &&
		refusedRevertRetry(r.Outcome, r.Reason) == nil
}

// ReserveRollback holds the current registration against replacement for the
// short claim, never for the actual DDL. It must invoke claim synchronously.
type ReserveRollback func(ctx context.Context, claim func() error) error

type operatorReview struct {
	RollbackReview
	reserve ReserveRollback
}

type reviewContextKey struct{}

// RollbackReviewed keeps both the normal standing policy and the stored rollback
// contract. The last compare runs inside the write that claims this execution.
func (e *Executor) RollbackReviewed(ctx context.Context, r RollbackReview, reason string,
	reserve ReserveRollback,
) error {
	if !r.Valid() || reserve == nil || strings.TrimSpace(reason) == "" {
		return ErrRollbackChanged
	}
	gate := &operatorReview{r, reserve}
	return e.RollbackAction(context.WithValue(ctx, reviewContextKey{}, gate), r.ID, reason)
}

func operatorReviewFrom(ctx context.Context) *operatorReview {
	r, _ := ctx.Value(reviewContextKey{}).(*operatorReview)
	return r
}

func (r *operatorReview) claim(ctx context.Context, run func(context.Context) error) error {
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	claimed := false
	err := r.reserve(short, func() error {
		if err := run(short); err != nil {
			return err
		}
		claimed = true
		return nil
	})
	if err == nil && !claimed {
		return ErrRollbackChanged
	}
	return err
}

const reviewedWhere = ` WHERE id=$1 AND executed_at=$2 AND action_type=$3
 AND finding_id IS NOT DISTINCT FROM $4 AND sql_executed=$5 AND rollback_sql=$6
 AND outcome=$7 AND COALESCE(rollback_reason,'')=$8`

func (r *operatorReview) match() []any {
	return []any{r.ID, r.At, r.Kind, r.Finding, r.SQL, r.Reverse, r.Outcome, r.Reason}
}

func (e *Executor) claimOperatorRollback(ctx context.Context, id int64) error {
	if r := operatorReviewFrom(ctx); r != nil {
		if r.ID != id {
			return ErrRollbackChanged
		}
		return r.claim(ctx, func(short context.Context) error {
			tag, err := e.pool.Exec(short, `/* pg_sage executor */ UPDATE sage.action_log
 SET outcome='rolling_back',measured_at=now()`+reviewedWhere, r.match()...)
			if err != nil {
				return fmt.Errorf("claim reviewed rollback %d: %w", id, err)
			}
			if tag.RowsAffected() != 1 {
				return ErrRollbackChanged
			}
			return nil
		})
	}
	if !e.claimRollback(ctx, id) {
		return fmt.Errorf("action already rolled back or rollback in progress")
	}
	return nil
}

// A replacement claims the log and the index pair in one existing transaction.
func (r *operatorReview) lockPair(ctx context.Context, tx pgx.Tx, pair *indexReplaceRecord) error {
	if r.ID != pair.ActionLogID || r.Kind != ActionTypeReplaceIndex ||
		r.SQL != pair.pairSQL() || r.Reverse != pair.rollbackSQL() {
		return ErrRollbackChanged
	}
	var one int
	err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT 1 FROM sage.action_log`+
		reviewedWhere+` FOR UPDATE`, r.match()...).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRollbackChanged
	}
	return err
}

// Preview uses the executor's DDL normalization and the rollback contract,
// not the original change's risk. A legacy hint needs a separate live lookup
// before anyone knows the exact statement. Never offer its unscoped DELETE.
func (r RollbackReview) Preview() (sql, risk, unavailable string) {
	const unclassified = "This reversal needs an operator to check its SQL and target."
	if !r.Valid() {
		return "", "", unclassified
	}
	if _, legacy := legacyHintDeleteQueryID(r.Reverse); legacy {
		return "", "", "Review the recorded hint before removing it."
	}
	if r.Kind == ActionTypeReplaceIndex {
		if _, err := ParseIndexReplace(r.SQL, r.Reverse); err != nil {
			return "", "", unclassified
		}
		return r.Reverse, replaceIndexContract().BaseRiskTier, ""
	}
	if err := RejectSignalRollback(r.Reverse); err != nil {
		return "", "", "A session signal cannot undo a change. Review the current incident."
	}
	if err := ValidateExecutorSQL(r.Reverse); err != nil {
		if strings.Contains(err.Error(), "schema-qualified") {
			return "", "", "This rollback requires a schema-qualified target."
		}
		return "", "", unclassified
	}
	statement := concurrentIndexRollbackSQL(r.Reverse)
	contract, ok := rollbackContractFor(r.SQL, statement)
	if !ok || contract.BaseRiskTier == "" {
		return "", "", unclassified
	}
	return statement, contract.BaseRiskTier, ""
}
