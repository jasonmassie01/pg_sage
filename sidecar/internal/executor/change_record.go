package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// A receipt writer has a short lifetime separate from the action itself.
// The row lock serializes acknowledgements after a lost COMMIT reply.
type changeWriter struct {
	ctx context.Context
	tx  pgx.Tx
}

func (w changeWriter) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return w.tx.QueryRow(w.ctx, sql, args...)
}

// Only an independently proven build may settle an unrecorded attempt.
type verifiedReceiptKey struct{}

func claimReceipt(ctx context.Context, tx pgx.Tx, id int64, cause error) (int64, error) {
	var state string
	var action int64
	err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT state,COALESCE(action_id,0)
 FROM sage.execution_attempt WHERE id=$1 FOR UPDATE`, id).Scan(&state, &action)
	switch {
	case err != nil:
		return 0, err
	case state == "executed_but_unrecorded" && cause == nil && ctx.Value(verifiedReceiptKey{}) == id:
		_, err = tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.execution_attempt
      SET state='indeterminate' WHERE id=$1 AND state='executed_but_unrecorded'`, id)
		return 0, err
	case state == "indeterminate" && action == 0:
		return 0, nil
	case action > 0 && ((state == "recorded" && cause == nil) || (state == "failed" && cause != nil)):
		return action, nil
	default:
		return 0, fmt.Errorf("attempt %d already settled as %s", id, state)
	}
}

func (e *Executor) writeAttempt(ctx context.Context, id int64, claim *recommendation.Claim,
	cause error, insert func(actionLogWriter) (int64, error)) (int64, error) {
	var action int64
	err := pgx.BeginTxFunc(ctx, e.controlDB(), readCommitted, func(tx pgx.Tx) error {
		var err error
		action, err = claimReceipt(ctx, tx, id, cause)
		if err != nil || action > 0 {
			return err
		}
		action, err = insert(changeWriter{ctx, tx})
		if err != nil {
			return err
		}
		if action <= 0 {
			return errors.New("action ledger returned no identity")
		}
		if claim != nil {
			if cause != nil {
				_, err = recommendation.RecordFailureTx(ctx, tx, *claim, cause.Error(), &action)
			} else {
				err = recommendation.RecordAppliedTx(ctx, tx, *claim, action)
			}
			if err != nil {
				return err
			}
		}
		return settleAttempt(ctx, tx, id, action, cause)
	})
	return action, err
}

func transientReceiptError(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40001", "40P01", "55P03", "57014", "53300":
			return true
		}
	}
	return ambiguousExecution(err) || pgconn.SafeToRetry(err)
}

func (e *Executor) persistAttempt(ctx context.Context, id int64, claim *recommendation.Claim,
	cause error, insert func(actionLogWriter) (int64, error)) (int64, error) {
	if !store.OwnsChange(ctx) {
		return e.writeAttempt(ctx, id, claim, cause, insert)
	}
	var last error
	// Control connections cap each statement at five seconds. Budget wall
	// time across transactions, without raising that limit for other users.
	deadline := time.Now().Add(5 * time.Minute)
	for delay := 0; time.Now().Before(deadline); delay = min(5, delay*2+1) {
		if delay > 0 {
			select {
			case <-e.shutdownCh:
				return 0, last
			case <-time.After(time.Duration(delay) * time.Second):
			}
		}
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		recorded, err := e.writeAttempt(save, id, claim, cause, insert)
		cancel()
		if err == nil {
			return recorded, nil
		}
		last = err
		e.logFn("executor", "recording attempt %d: %v", id, err)
		if !transientReceiptError(err) {
			break
		}
	}
	return 0, last
}
