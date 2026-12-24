//go:build integration

package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type adminQueryDeadlines struct {
	mu          sync.Mutex
	read, write time.Time
}

func (d *adminQueryDeadlines) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.read.IsZero() && strings.Contains(data.SQL, "count(*) FROM sage.users"):
		d.read, _ = ctx.Deadline()
	case strings.Contains(data.SQL, "INSERT INTO sage.users"):
		d.write, _ = ctx.Deadline()
	}
	return ctx
}

func (*adminQueryDeadlines) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Observe actual server calls and the account after commit. No password data
// or query arguments are retained by this tracer.
func TestBootstrapAdminBudgetsReadAndWriteSeparately(t *testing.T) {
	p := setupTestPool(t)
	cfg := p.Config()
	tr := new(adminQueryDeadlines)
	cfg.ConnConfig.Tracer = tr
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	err = BootstrapGeneratedAdmin(ctx, pool, "seed@example.org", "test-first-sign-in")
	if err != nil {
		t.Fatal(err)
	}
	tr.mu.Lock()
	first, last := tr.read, tr.write
	tr.mu.Unlock()
	if first.IsZero() || !last.After(first) || time.Until(last) > 10*time.Second {
		t.Fatalf("expected independent bounded reads and writes, deadlines %v then %v", first, last)
	}
	var forced bool
	err = p.QueryRow(ctx, `SELECT must_change_password FROM sage.users
        WHERE email='seed@example.org' AND role='admin'`).Scan(&forced)
	if err != nil || !forced {
		t.Fatalf("generated first sign-in requirement, forced=%t err=%v", forced, err)
	}
}

func TestBootstrapAdminConcurrentStartsOnlyOneWinner(t *testing.T) {
	pool := setupTestPool(t)
	ctx := context.Background()
	ready := make(chan struct{})
	replies := make(chan error, 2)
	for _, email := range []string{"one@example.org", "two@example.org"} {
		go func() {
			<-ready
			replies <- BootstrapAdmin(ctx, pool, email, "test-only-sign-in")
		}()
	}
	close(ready)
	successes, refused := 0, 0
	for range 2 {
		switch err := <-replies; {
		case err == nil:
			successes++
		case errors.Is(err, errBootstrapOccupied):
			refused++
		default:
			t.Errorf("unexpected first account failure: %v", err)
		}
	}
	count, err := UserCount(ctx, pool)
	if err != nil || count != 1 || successes != 1 || refused != 1 {
		t.Fatalf("accounts=%d winners=%d refused=%d err=%v", count, successes, refused, err)
	}
}

func TestBootstrapAdminCancellationCannotCreateAnAccount(t *testing.T) {
	pool := setupTestPool(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := BootstrapAdmin(ctx, pool, "cancel@example.org", "test-only-sign-in")
	count, readErr := UserCount(context.Background(), pool)
	if !errors.Is(err, context.Canceled) || readErr != nil || count != 0 {
		t.Fatalf("cancellation=%v users=%d read=%v", err, count, readErr)
	}
}
