package decide

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/agentguard"
)

// releaseTimeout bounds the rollback that ends a hold.
const releaseTimeout = 5 * time.Second

// HoldActive is the cross-database re-check (spec §6.2.7).
// Principals live in the control database while writes commit in the
// target, so from the re-authorization until the target COMMIT returns,
// the executor holds the principal's row FOR SHARE on the control
// database. The kill takes FOR UPDATE on the same row with a 2 s
// lock_timeout, so it waits for in-flight commits and no new one starts
// once it holds the row. release ends the hold; it is idempotent.
//
// A principal that is not active is denied (agent_frozen, or
// agent_retired for a retired or unknown one).
func HoldActive(ctx context.Context, control *pgxpool.Pool, principalID string) (
	func(), error) {
	return HoldWatched(ctx, control, principalID, "", nil)
}

// HoldWatched uses the same read-committed transaction for the row hold and
// stop observation. This never consumes another session from the control pool.
func HoldWatched(ctx context.Context, control *pgxpool.Pool, principalID, database string,
	stop func()) (func(), error) {
	if principalID == "" {
		return nil, fmt.Errorf("%w: a hold needs a principal id", agentguard.ErrInvalid)
	}
	if control == nil {
		return nil, agentguard.ErrUnavailable
	}
	tx, err := control.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("agentguard: holding principal %s: %w", principalID, err)
	}
	release := releaser(tx)
	var status string
	err = tx.QueryRow(ctx, `/* pg_sage guard_principal_hold v1 */
SELECT status FROM sage.guard_principals WHERE id = $1 FOR SHARE`, principalID).
		Scan(&status)
	if err == nil && status == string(agentguard.StatusActive) {
		if stop == nil {
			return release, nil
		}
		blocked, err := stopRequested(ctx, tx, principalID, database)
		if err != nil || blocked {
			release()
			if err != nil {
				return nil, err
			}
			return nil, &agentguard.DeniedError{Reason: agentguard.ReasonFrozen,
				Detail: "An agent stop is in progress."}
		}
		return watchStop(ctx, tx, principalID, database, stop, release), nil
	}
	release()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, &agentguard.DeniedError{Reason: agentguard.ReasonRetired,
			Detail: "principal " + principalID + " does not exist"}
	case err != nil:
		return nil, fmt.Errorf("agentguard: holding principal %s: %w", principalID, err)
	case status == string(agentguard.StatusFrozen):
		return nil, &agentguard.DeniedError{Reason: agentguard.ReasonFrozen,
			Detail: "principal " + principalID + " was frozen before its change committed"}
	}
	return nil, &agentguard.DeniedError{Reason: agentguard.ReasonRetired,
		Detail: "principal " + principalID + " is " + status}
}

func releaser(tx pgx.Tx) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
			defer cancel()
			_ = tx.Rollback(ctx) // read-only lock holder: nothing to keep
		})
	}
}

func stopRequested(ctx context.Context, tx pgx.Tx, id, database string) (bool, error) {
	var blocked bool
	err := tx.QueryRow(ctx, `/* pg_sage guard_hold */
		SELECT EXISTS (SELECT FROM sage.guard_kills WHERE finished_at IS NULL AND
		    (scope='all' OR (scope='principal' AND target=$1)
		    OR (scope='database' AND target=$2)))
		OR EXISTS (SELECT FROM sage.guard_freezes WHERE cleared_at IS NULL AND
		    (scope='fleet' OR (scope='principal' AND target=$1)
		    OR (scope='database' AND target=$2)))`, id, database).Scan(&blocked)
	if err != nil {
		return false, fmt.Errorf("check agent stop before continuing: %w", err)
	}
	return blocked, nil
}

func watchStop(ctx context.Context, tx pgx.Tx, id, database string, stop, release func()) func() {
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		stopping := false
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				stop()
				return
			case <-ticker.C:
				if !stopping {
					check, cancel := context.WithTimeout(ctx, time.Second)
					blocked, err := stopRequested(check, tx, id, database)
					cancel()
					stopping = blocked || err != nil
				}
				if stopping {
					stop()
				}
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(done)
		<-ended
		release()
	})
}
