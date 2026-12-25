package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
)

// The six-writer integration test exercises lock contention. Here, failing
// authentication input must never acquire a lock or advance the sequence.
func TestInvalidAdminCannotTouchSequence(t *testing.T) {
	deps := productionAdminDeps()
	reset, closed := 0, 0
	deps.open = func(context.Context, string) (*pgxpool.Pool, error) { return nil, nil }
	deps.close = func(*pgxpool.Pool) { closed++ }
	deps.resetSequence = func(context.Context, *pgxpool.Pool) error {
		reset++
		return errors.New("unexpected sequence operation")
	}
	cfg := adminConfig{Email: "admin@example.com", Password: strings.Repeat("x", 73)}
	id, err := createAdmin(t.Context(), cfg, deps)
	if id != 0 || !errors.Is(err, auth.ErrPasswordPolicy) ||
		strings.Contains(err.Error(), cfg.Password) {
		t.Fatal("expected password policy error without credential disclosure")
	}
	cfg.Email, cfg.Password = "  ", goodPassword
	id, err = createAdmin(t.Context(), cfg, deps)
	if id != 0 || err == nil || !strings.Contains(err.Error(), "email required") {
		t.Fatal("expected an empty-email error before touching the sequence")
	}
	if reset != 0 || closed != 2 {
		t.Fatalf("sequence operations=%d pool closures=%d, want 0 and 2", reset, closed)
	}
}
