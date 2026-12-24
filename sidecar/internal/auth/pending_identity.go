package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrOAuthWaiting = errors.New("administrator approval required")
	ErrNoPending    = errors.New("this sign-in request is no longer waiting")
)

// A waiting user is also disabled for readers from before migration 225.
// Serialize decisions and the capacity check with existing changes to users.
func queueIdentity(ctx context.Context, pool *pgxpool.Pool, id Identity, provider string) error {
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE sage.users IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return fmt.Errorf("lock sign-in requests: %w", err)
		}
		tag, err := tx.Exec(ctx, `
 INSERT INTO sage.users (email,role,oauth_provider,oauth_issuer,oauth_subject,
                         pending_since,disabled_at)
 SELECT $1::text,'viewer',$2,$3,$4,now(),now()
 WHERE NOT EXISTS (SELECT FROM sage.users WHERE lower(email)=lower($1::text))
 AND (SELECT count(*) FROM sage.users WHERE pending_since IS NOT NULL)<50
 ON CONFLICT DO NOTHING`, id.Email, provider, id.Issuer, id.Subject)
		if err != nil {
			return fmt.Errorf("requesting sign-in: %w", err)
		}
		if tag.RowsAffected() == 1 {
			return nil
		}
		var pending bool
		err = tx.QueryRow(ctx, `SELECT pending_since IS NOT NULL
    FROM sage.users WHERE oauth_issuer=$1 AND oauth_subject=$2`,
			id.Issuer, id.Subject).Scan(&pending)
		if err == nil && pending {
			return nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return ErrOAuthNotOnList
	})
	if err != nil {
		return err
	}
	return ErrOAuthWaiting
}

func ApproveOAuthUser(ctx context.Context, pool *pgxpool.Pool, userID int, role string) error {
	if !IsValidRole(role) {
		return ErrInvalidRole
	}
	if pool == nil || userID <= 0 {
		return ErrNoPending
	}
	tag, err := pool.Exec(ctx, `UPDATE sage.users SET role=$2,pending_since=NULL,disabled_at=NULL
 WHERE id=$1 AND pending_since > now()-interval '7 days' AND disabled_at IS NOT NULL
 AND password IS NULL AND oauth_issuer IS NOT NULL AND oauth_subject IS NOT NULL`, userID, role)
	if err != nil {
		return fmt.Errorf("approve sign-in request: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNoPending
	}
	return nil
}

func CleanPendingUsers(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return errors.New("cleaning pending sign-ins: no database pool")
	}
	_, err := pool.Exec(ctx, `DELETE FROM sage.users WHERE pending_since <= now()-interval '7 days'
 AND disabled_at IS NOT NULL AND last_login IS NULL AND password IS NULL`)
	if err != nil {
		return fmt.Errorf("cleaning pending sign-ins: %w", err)
	}
	return nil
}

func decidePending(ctx context.Context, tx pgx.Tx, userID int, disabled bool) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, "SELECT pending_since IS NOT NULL FROM sage.users WHERE id=$1",
		userID).Scan(&pending); err != nil {
		return false, err
	}
	if !pending {
		return false, nil
	}
	if !disabled {
		return false, ErrOAuthWaiting
	}
	_, err := tx.Exec(ctx, "UPDATE sage.users SET pending_since=NULL,disabled_at=now() WHERE id=$1", userID)
	return err == nil, err
}
