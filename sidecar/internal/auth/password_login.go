package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrLoginLimited indicates a refusal before password verification.
var ErrLoginLimited = errors.New("password login limited")

// ErrPasswordLookup identifies a store failure before password comparison.
var ErrPasswordLookup = errors.New("password account unavailable")

// LoginWithPassword validates browser recognition against this account,
// then consults the caller's limit before doing any password comparison.
// Only the stored digest of a known browser may select an independent limit.
func LoginWithPassword(ctx context.Context, pool *pgxpool.Pool,
	email, password, browser, sourceIP string, admit func(string) bool,
) (*User, string, string, error) {
	if pool == nil || admit == nil {
		return nil, "", "", fmt.Errorf("password login unavailable")
	}
	old, _ := sessionTokenHash(browser)
	u, hash, err := checkLogin(ctx, pool, email, password, old, admit)
	if err != nil {
		return nil, "", "", err
	}
	client, err := newSessionToken()
	if err != nil {
		return nil, "", "", fmt.Errorf("creating browser cookie: %w", err)
	}
	session, err := passwordSession(ctx, pool, u.ID, hash, hashToken(client), old, sourceIP)
	if err != nil {
		return nil, "", "", err
	}
	return u, session, client, nil
}

func checkLogin(ctx context.Context, pool *pgxpool.Pool,
	email, password, client string, admit func(string) bool) (*User, string, error) {
	u, hash, known, err := passwordAccount(ctx, pool, email, client)
	missing := errors.Is(err, errNoPasswordAccount)
	if err != nil && !missing {
		return nil, "", fmt.Errorf("%w: %w", ErrPasswordLookup, err)
	}
	if !known {
		client = ""
	}
	if admit != nil && !admit(client) {
		return nil, "", ErrLoginLimited
	}
	// Initialize once after admission, regardless of account type. Even
	// the first admitted login pays the same setup cost on either path.
	fallback, err := timingEqualizerHash()
	if err != nil {
		return nil, "", err
	}
	if missing {
		hash = string(fallback)
	}
	// Always run the comparison. A match with the fallback cannot sign in.
	valid := CheckPassword(hash, password)
	if missing || !valid {
		return nil, "", ErrInvalidCredentials
	}
	return u, hash, nil
}

// The row update serializes rotations. Replace the current browser, keep
// at most ten digests, and commit the session and its audit entry together.
// Recheck password and status in case the account changed during bcrypt.
func passwordSession(ctx context.Context, pool *pgxpool.Pool, id int,
	passwordHash, client, previous, sourceIP string) (string, error) {
	token, err := newSessionToken()
	if err != nil {
		return "", fmt.Errorf("creating session: %w", err)
	}
	// A blocked audit must not delay sign-in indefinitely. Use an explicit
	// transaction so that cancelling a blocked statement cannot leave an
	// auto-commit write to finish after the caller has been refused.
	write, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = pgx.BeginFunc(write, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(write, `/* pg_sage auth_password_session v2 */
 WITH accepted AS (
 UPDATE sage.users SET last_login=now(),
 known_clients=(jsonb_build_array($3::text) || (known_clients - $4::text)) - 10
 WHERE id=$1 AND password=$2 AND disabled_at IS NULL RETURNING id
 ), issued AS (
 INSERT INTO sage.sessions(user_id,expires_at,token_hash)
 SELECT id,now()+make_interval(secs => $5),$6 FROM accepted RETURNING user_id
 )
 INSERT INTO sage.auth_audit(event,actor_user_id,target_user_id,detail,source_ip)
 SELECT $7,user_id,user_id,'{"method":"password"}'::jsonb,$8 FROM issued`,
			id, passwordHash, client, previous, SessionDuration.Seconds(), hashToken(token),
			AuditLoginSucceeded, sourceIP)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrInvalidCredentials
		}
		return write.Err()
	})
	if err != nil {
		return "", fmt.Errorf("recording password login and audit: %w", err)
	}
	return token, nil
}
