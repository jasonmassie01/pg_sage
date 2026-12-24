package main

import (
	"context"
	"fmt"
	"net/mail"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/appmode"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/ownerfile"
)

type bootstrapAdminCredentials struct {
	email    string
	password string
	supplied bool
}

// loadBootstrapAdminCredentials is called only for an empty users table.
// A configured secret seeds the first account; it never resets an account.
func loadBootstrapAdminCredentials() (bootstrapAdminCredentials, error) {
	email := os.Getenv("SAGE_BOOTSTRAP_ADMIN_EMAIL")
	password := os.Getenv("SAGE_BOOTSTRAP_ADMIN_PASSWORD")
	file := os.Getenv("SAGE_BOOTSTRAP_ADMIN_PASSWORD_FILE")
	if email == "" && password == "" && file == "" {
		// A generated password is printed to stderr, which Apps keeps in its
		// logs; the App auth loader refuses this first, so this is a backstop.
		if appmode.InApps(os.Getenv) {
			return bootstrapAdminCredentials{}, fmt.Errorf(
				"refusing to generate and print an admin password inside Databricks Apps; "+
					"start pg_sage with %s=%s", appmode.AuthModeEnv, appmode.AuthMode)
		}
		password, err := generateRandomPassword(adminPassLen)
		return bootstrapAdminCredentials{email: adminEmail, password: password}, err
	}
	invalid := bootstrapAdminCredentials{}
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || address.Name != "" || strings.ContainsAny(email, "\r\n") {
		return invalid, fmt.Errorf("SAGE_BOOTSTRAP_ADMIN_EMAIL must be a plain email address")
	}
	if (password == "") == (file == "") {
		return invalid, fmt.Errorf("set exactly one of SAGE_BOOTSTRAP_ADMIN_PASSWORD or SAGE_BOOTSTRAP_ADMIN_PASSWORD_FILE")
	}
	if file != "" {
		password, err = readBootstrapAdminPassword(file)
		if err != nil {
			return invalid, err
		}
	}
	// The account password policy (apiauth-03): 12 to 72 bytes (bcrypt's
	// limit), not the email. It also catches short or empty secret values.
	if err := auth.ValidatePassword(email, password); err != nil {
		return invalid, fmt.Errorf("bootstrap admin password: %w", err)
	}
	return bootstrapAdminCredentials{email: email, password: password, supplied: true}, nil
}

// createBootstrapAdmin creates the first admin. A generated password was
// printed to stderr, so the account must replace it at first sign-in; an
// operator-supplied secret is the operator's choice and is not forced.
func createBootstrapAdmin(
	ctx context.Context, pool *pgxpool.Pool, c bootstrapAdminCredentials,
) error {
	if c.supplied {
		return auth.BootstrapAdmin(ctx, pool, c.email, c.password)
	}
	return auth.BootstrapGeneratedAdmin(ctx, pool, c.email, c.password)
}

func readBootstrapAdminPassword(path string) (string, error) {
	return ownerfile.Read(path, "SAGE_BOOTSTRAP_ADMIN_PASSWORD_FILE")
}
