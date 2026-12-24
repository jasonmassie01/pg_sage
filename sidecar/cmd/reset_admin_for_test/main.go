// Test helper: resets an admin password for browser test authentication.
// NOT for production use.
// The operator chose the password, so it clears must_change_password
// (apiauth-03): a generated bootstrap password would otherwise still hold
// the session to the change form.
//
// The full-surface fixture runs go run ./cmd/reset_admin_for_test -fixture-env.
// PG_SAGE_TEST_RESET_CONFIG names its YAML and PG_SAGE_TEST_RESET_PASSWORD the
// provisioned test admin credential. Explicit flag callers ignore both.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/sagepool"
	"gopkg.in/yaml.v3"
)

type resetConfig struct {
	DSN      string
	Email    string
	Password string
	fixture  bool
}

type resetDeps struct {
	open   func(context.Context, string) (*pgxpool.Pool, error)
	close  func(*pgxpool.Pool)
	hash   func(string) (string, error)
	update func(context.Context, *pgxpool.Pool, string, string) (int64, error)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr, productionResetDeps()))
}

// run is main without the process exit: 2 on a usage error, 1 on a failure
// (apiauth-14).
func run(args []string, stderr io.Writer, deps resetDeps) int {
	cfg, err := loadResetConfig(args)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}
	rows, err := resetAdmin(context.Background(), cfg, deps)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = fmt.Fprintf(stderr, "reset password for %s (rows=%d)\n", cfg.Email, rows)
	return 0
}

func loadResetConfig(args []string) (resetConfig, error) {
	if len(args) > 0 && args[0] == "-fixture-env" {
		if len(args) != 1 {
			return resetConfig{}, fmt.Errorf("fixture mode cannot be combined with other flags")
		}
		return fixtureResetConfig()
	}
	fs := flag.NewFlagSet("reset_admin_for_test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dsn := fs.String("dsn", "", "postgres DSN")
	email := fs.String("email", "admin@pg-sage.local", "admin email")
	password := fs.String("password", "", "new password (min 12 chars)")
	if err := fs.Parse(args); err != nil {
		return resetConfig{}, err
	}
	if *dsn == "" || *password == "" {
		return resetConfig{}, fmt.Errorf("dsn and password are required")
	}
	if len(*password) < 12 {
		return resetConfig{}, fmt.Errorf("password must be at least 12 characters")
	}
	return resetConfig{DSN: *dsn, Email: *email, Password: *password}, nil
}

// Only the first, local testdb is the fixture's authentication store. Build a new
// URL so neither another database's connection settings nor ambient DSNs can target it.
func fixtureResetConfig() (resetConfig, error) {
	password := os.Getenv("PG_SAGE_TEST_RESET_PASSWORD")
	if len(password) < 12 || strings.TrimSpace(password) == "" {
		return resetConfig{}, fmt.Errorf("set a fixture password of at least 12 characters")
	}
	var cfg struct {
		Mode      string
		Databases []struct {
			Name, Host, User, Password, Database, SSLMode string
			Port                                          int
		}
	}
	data, err := os.ReadFile(os.Getenv("PG_SAGE_TEST_RESET_CONFIG"))
	if err != nil || yaml.Unmarshal(data, &cfg) != nil || cfg.Mode != "fleet" ||
		len(cfg.Databases) == 0 {
		return resetConfig{}, fmt.Errorf("provide the full-surface fixture YAML")
	}
	db := cfg.Databases[0]
	if db.Name != "testdb" || db.Database != db.Name || db.Host != "127.0.0.1" ||
		db.Port != 5433 || db.User != "postgres" || db.SSLMode != "disable" ||
		strings.TrimSpace(db.Password) == "" || strings.Contains(db.Password, "${") {
		return resetConfig{}, fmt.Errorf("expected the loopback testdb fixture on port 5433")
	}
	for _, other := range cfg.Databases[1:] {
		if other.Name == db.Name {
			return resetConfig{}, fmt.Errorf("ambiguous primary fixture database")
		}
	}
	dsn := url.URL{Scheme: "postgres", Host: "127.0.0.1:5433", Path: "/testdb",
		User: url.UserPassword(db.User, db.Password), RawQuery: "sslmode=disable"}
	return resetConfig{DSN: dsn.String(), Email: "admin@pg-sage.local",
		Password: password, fixture: true}, nil
}

func (cfg resetConfig) failure(step string, err error) error {
	if cfg.fixture {
		return fmt.Errorf("%s: check the fixture configuration and credentials", step)
	}
	return fmt.Errorf("%s: %w", step, err)
}

func resetAdmin(
	ctx context.Context, cfg resetConfig, deps resetDeps,
) (int64, error) {
	pool, err := deps.open(ctx, cfg.DSN)
	if err != nil {
		return 0, cfg.failure("connect to admin database", err)
	}
	defer deps.close(pool)
	hash, err := deps.hash(cfg.Password)
	if err != nil {
		return 0, cfg.failure("hash admin password", err)
	}
	rows, err := deps.update(ctx, pool, hash, cfg.Email)
	if err != nil {
		return 0, cfg.failure("update admin password", err)
	}
	if rows == 0 {
		return 0, fmt.Errorf("no user with email %q", cfg.Email)
	}
	return rows, nil
}

func productionResetDeps() resetDeps {
	return resetDeps{
		open: openResetPool,
		close: func(pool *pgxpool.Pool) {
			pool.Close()
		},
		hash: auth.HashPassword,
		update: func(
			ctx context.Context, pool *pgxpool.Pool, hash, email string,
		) (int64, error) {
			tag, err := pool.Exec(ctx,
				"UPDATE sage.users SET password=$1, must_change_password=false "+
					"WHERE email=$2", hash, email)
			return tag.RowsAffected(), err
		},
	}
}

// openResetPool connects and pings: a pool connects lazily, so an
// unreachable server would otherwise surface at the first query.
func openResetPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	pool, err := sagepool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
