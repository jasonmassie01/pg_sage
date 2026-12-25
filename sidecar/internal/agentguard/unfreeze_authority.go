package agentguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReleaseSession identifies the server's authoritative session store. In a fleet
// the agent governance store may have unrelated users with the same numeric IDs.
// A direct caller without an HTTP session uses the governance store's users.
type ReleaseSession struct {
	Users     *pgxpool.Pool
	CreatedAt time.Time
}

// ErrReleaseVerification suppresses internal database diagnostics at the API boundary.
var ErrReleaseVerification = errors.New("agentguard: release authority cannot be verified")

func verificationUnavailable(err error) error {
	return fmt.Errorf("%w: %w: %w", ErrReleaseVerification, ErrUnavailable, err)
}

// Hold the authoritative account locks through the control commit. A common pool
// uses just one transaction, including when the pool allows only one connection.
// Separate pools never commit writes to the authentication database.
func (s *Switch) releaseTransaction(ctx context.Context, session *ReleaseSession,
	run func(tx, users pgx.Tx) error) error {
	control := s.store.Pool()
	if control == nil {
		return ErrUnavailable
	}
	if session != nil && session.Users == nil {
		return verificationUnavailable(errors.New("missing session store"))
	}
	tx, err := s.beginReview(ctx, control)
	if err != nil {
		return err
	}
	defer s.closeReview(ctx, tx)
	users := tx
	if session != nil && session.Users != control {
		users, err = s.beginReview(ctx, session.Users)
		if err != nil {
			return err
		}
		defer s.closeReview(ctx, users)
	}
	if err := run(tx, users); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Switch) beginReview(ctx context.Context, pool *pgxpool.Pool) (pgx.Tx, error) {
	bounded, cancel := context.WithTimeout(ctx, s.cfg.LockTimeout)
	defer cancel()
	tx, err := pool.Begin(bounded)
	if err != nil {
		return nil, verificationUnavailable(err)
	}
	ms := max(int64(1), s.cfg.LockTimeout.Milliseconds())
	_, err = tx.Exec(bounded, `SELECT set_config('lock_timeout',$1,true)`, fmt.Sprintf("%dms", ms))
	if err != nil {
		s.closeReview(ctx, tx)
		return nil, verificationUnavailable(err)
	}
	return tx, nil
}

func (s *Switch) closeReview(ctx context.Context, tx pgx.Tx) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.LockTimeout)
	defer cancel()
	if err := tx.Rollback(cleanup); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		// pgx discards a connection if rollback fails. Keep the control decision intact.
		slog.Warn("agentguard: failed to close release transaction; connection discarded")
	}
}

// Re-read under a row lock, even for a single-operator release. A session actor
// is bound to both the stored email and (when supplied) its account creation time.
func (so signoff) activeAdmin(ctx context.Context, id int, actor string,
	requested time.Time, current bool) (bool, error) {
	var email string
	var created time.Time
	err := so.users.QueryRow(ctx, `/* pg_sage guard_unfreeze_review v1 */
		SELECT email, created_at FROM sage.users WHERE id = $1 AND role = 'admin'
			AND disabled_at IS NULL AND NOT must_change_password AND isfinite(created_at)
		FOR SHARE`, id).Scan(&email, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, verificationUnavailable(err)
	}
	if so.session != nil {
		if email != actor {
			return false, nil
		}
		if current && !so.session.CreatedAt.IsZero() && !so.session.CreatedAt.Equal(created) {
			return false, nil
		}
	}
	return current || !created.After(requested), nil
}

// Check time on the control database *after* the principal, freeze, request
// and user locks. PostgreSQL now() would still be the transaction's start.
func (so *signoff) currentRequest(ctx context.Context, tx pgx.Tx,
	p *pendingReq) (*pendingReq, error) {
	var active bool
	var err error
	if p != nil {
		active, err = so.activeAdmin(ctx, p.userID, p.by, p.requested, false)
		if err != nil {
			return nil, err
		}
	}
	expired, err := so.verifyReview(ctx, tx, p)
	if err != nil || p == nil {
		return nil, err
	}
	// A legacy request carries no proof. Never infer what a prior actor saw.
	active = active && len(so.reviewScope) > 0 && bytes.Equal(p.scope, so.reviewScope)
	if active && !expired {
		return p, nil
	}
	status := "superseded"
	if expired {
		status = "expired"
	}
	err = releaseWritten(tx.QueryRow(ctx, `/* pg_sage guard_unfreeze_review v1 */
        UPDATE sage.guard_unfreeze_requests SET status = $2, decided_at = clock_timestamp()
        WHERE id = $1 AND status = 'pending'
        RETURNING id=$1 AND status=$2 AND decided_at IS NOT NULL`, p.id, status), "stale release")
	return nil, err
}

// The control transaction holds one connection until every target is done.
// Each target needs an ALTER ROLE transaction and an independent attempt receipt.
// Check the whole plan before starting. A review alone never needs this capacity.
func (s *Switch) reviewCapacity(plan []unfreezeRun, session *ReleaseSession) error {
	control := s.store.Pool()
	for _, run := range plan {
		pool := run.target.Pool
		need := int32(2)
		if pool == control || (session != nil && pool == session.Users) {
			need++
		}
		if pool == nil || pool.Stat().MaxConns() < need || control.Stat().MaxConns() < 2 {
			return fmt.Errorf("%w: unfreeze needs two control and %d target connections",
				ErrUnavailable, need)
		}
	}
	return nil
}
