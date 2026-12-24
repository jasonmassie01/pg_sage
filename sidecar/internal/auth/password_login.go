package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrLoginLimited indicates a refusal before password verification.
var ErrLoginLimited = errors.New("password login limited")

// LoginWithPassword validates browser recognition against this account,
// then consults the caller's limit before doing any password comparison.
// Only the stored digest of a known browser may select an independent limit.
func LoginWithPassword(ctx context.Context, pool *pgxpool.Pool,
	email, password, browser string, admit func(string) bool) (*User, string, string, error) {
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
	session, err := passwordSession(ctx, pool, u.ID, hash, hashToken(client), old)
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
		return nil, "", err
	}
	if !known {
		client = ""
	}
	if admit != nil && !admit(client) {
		return nil, "", ErrLoginLimited
	}
	if missing {
		// Keep unknown, disabled, ambiguous and passwordless accounts indistinguishable.
		return nil, "", equalizeRefusalTiming(password)
	}
	if !CheckPassword(hash, password) {
		return nil, "", ErrInvalidCredentials
	}
	return u, hash, nil
}

// The row update serializes rotations. Replace the current browser, keep
// at most ten digests, and commit only when the session is also recorded.
// Recheck password and status in case the account changed during bcrypt.
func passwordSession(ctx context.Context, pool *pgxpool.Pool, id int,
	passwordHash, client, previous string) (string, error) {
	token, err := newSessionToken()
	if err != nil {
		return "", fmt.Errorf("creating session: %w", err)
	}
	tag, err := pool.Exec(ctx, `/* pg_sage auth_password_session v1 */
 WITH accepted AS (
 UPDATE sage.users SET last_login=now(),
 known_clients=(jsonb_build_array($3::text) || (known_clients - $4::text)) - 10
 WHERE id=$1 AND password=$2 AND disabled_at IS NULL RETURNING id
 )
 INSERT INTO sage.sessions(user_id,expires_at,token_hash)
 SELECT id,now()+make_interval(secs => $5),$6 FROM accepted`,
		id, passwordHash, client, previous, SessionDuration.Seconds(), hashToken(token))
	if err != nil {
		return "", fmt.Errorf("recording password login: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return "", ErrInvalidCredentials
	}
	return token, nil
}
