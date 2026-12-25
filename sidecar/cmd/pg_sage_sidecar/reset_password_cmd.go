package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/sagepool"
)

func recoveryArgs(args []string) (string, []string, error) {
	var email string
	var rest []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg != "--email" && !strings.HasPrefix(arg, "--email=") {
			rest = append(rest, arg)
			continue
		}
		if email != "" {
			return "", nil, config.ErrUsage
		}
		if arg == "--email" {
			i++
			if i == len(args) {
				return "", nil, config.ErrUsage
			}
			email = args[i]
		} else {
			email = strings.TrimPrefix(arg, "--email=")
		}
		email = strings.TrimSpace(email)
		if email == "" || strings.HasPrefix(email, "-") {
			return "", nil, config.ErrUsage
		}
	}
	return email, rest, nil
}

// Use exactly the login database selected at startup. This command never
// runs migrations, initializes a new control identity or creates an admin.
func recoveryTarget(c *config.Config) (string, error) {
	if c.HasMetaDB() {
		return c.MetaDB, nil
	}
	if !c.IsFleet() {
		return c.Postgres.DSN(), nil
	}
	name, _, warning := chooseControl(inspectMembers(c.Databases), c.FleetLearning.ControlDatabase)
	if name == "" || warning != "" && c.FleetLearning.ControlDatabase == "" {
		return "", errors.New("cannot safely identify the login database. Set fleet_learning.control_database")
	}
	for _, db := range c.Databases {
		if db.Name == name {
			return db.ConnString(), nil
		}
	}
	return "", errors.New("login database absent from the fleet")
}

func resetPasswordCommand(args []string, out, diag io.Writer) int {
	email, start, err := recoveryArgs(args)
	if err != nil {
		resetDiagnostic(diag, "Usage: pg_sage reset-password [--email ADDRESS] [options]")
		return 64
	}
	c, err := config.Load(start)
	if err != nil {
		resetDiagnostic(diag, "Cannot load startup settings. Check --config and your options.")
		return 64
	}
	dsn, err := recoveryTarget(c)
	if err != nil {
		resetDiagnostic(diag, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	p, err := sagepool.New(ctx, dsn)
	if err != nil {
		resetDiagnostic(diag, "Cannot reach the login database. Check its settings.")
		return 1
	}
	defer p.Close()
	temp, err := auth.ResetLocalAdmin(ctx, p, email)
	switch {
	case errors.Is(err, auth.ErrChooseLocalAdmin):
		resetDiagnostic(diag, err)
		return 64
	case errors.Is(err, auth.ErrNoPassword):
		resetDiagnostic(diag, "No active local administrator matches. SSO accounts use their identity provider.")
		return 1
	case err != nil:
		resetDiagnostic(diag, "Cannot reset the password. Check the login database, account and permissions.")
		return 1
	}
	resetDiagnostic(diag, "Old sessions ended. Sign in with the temporary password and change it.")
	if _, err := fmt.Fprintln(out, temp); err != nil {
		resetDiagnostic(diag, "Cannot display the temporary password. Run reset-password again.")
		return 1
	}
	return 0
}

// A closed diagnostics stream must not cause the password to be printed a
// second time. Keep the failure visible without copying the text or secret.
func resetDiagnostic(diag io.Writer, message any) {
	if _, err := fmt.Fprintln(diag, message); err != nil {
		logWarn("reset-password", "Could not write the diagnostic message.")
	}
}
