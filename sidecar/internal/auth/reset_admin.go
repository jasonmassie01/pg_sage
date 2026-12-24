package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrChooseLocalAdmin = errors.New("multiple local administrators. Select one with --email")

// ResetLocalAdmin is an offline recovery operation for the owner of the
// control database. Never enable an account, bypass SSO or promote a role.
// The password, session revocation and audit record commit together.
func ResetLocalAdmin(ctx context.Context, pool *pgxpool.Pool, email string) (string, error) {
	if pool == nil {
		return "", ErrUserNotFound
	}
	temp, err := temporaryPassword()
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,email FROM sage.users WHERE role='admin'
   AND disabled_at IS NULL AND password IS NOT NULL AND COALESCE(oauth_issuer,'')=''
   AND COALESCE(oauth_provider,'')='' AND ($1='' OR lower(email)=lower($1))
   ORDER BY id FOR UPDATE`, strings.TrimSpace(email))
		if err != nil {
			return fmt.Errorf("find local administrators: %w", err)
		}
		accounts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[localAdministrator])
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			return ErrNoPassword
		}
		if len(accounts) != 1 {
			names := make([]string, 0, len(accounts))
			for _, a := range accounts {
				names = append(names, fmt.Sprintf("%q", a.Email))
			}
			return fmt.Errorf("%w (%s)", ErrChooseLocalAdmin, strings.Join(names, ", "))
		}
		id := accounts[0].ID
		n, err := setPasswordTx(ctx, tx, id, temp, true, "")
		if err != nil {
			return err
		}
		return RecordAuthAudit(ctx, tx, AuthAuditEvent{Event: AuditPasswordReset,
			TargetUserID: id, Detail: map[string]any{"source": "local_cli", "sessions_ended": n}})
	})
	if err != nil {
		return "", err
	}
	return temp, nil
}

type localAdministrator struct {
	ID    int
	Email string
}
