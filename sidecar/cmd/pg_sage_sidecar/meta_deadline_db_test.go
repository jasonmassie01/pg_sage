package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The private startup pool may perform its migration checks concurrently.
// Only deadlines are captured, never query arguments.
type metaStepTrace struct {
	mu              sync.Mutex
	identity, users time.Time
}

func (d *metaStepTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case strings.Contains(data.SQL, "SELECT install_id::text FROM sage.control_identity"):
		d.identity, _ = ctx.Deadline()
	case strings.Contains(data.SQL, "SELECT count(*) FROM sage.users"):
		d.users, _ = ctx.Deadline()
	}
	return ctx
}

func (*metaStepTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestMetaControlAndAccountHaveIndependentQueryBudgets(t *testing.T) {
	t.Cleanup(saveLoginState())
	existing, _, _ := metaLifecycleFixture(t)
	cfg := existing.Pool.Config()
	trace := new(metaStepTrace)
	cfg.ConnConfig.Tracer = trace
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	state, err := initMetaDB(p, "fixture-encryption-passphrase")
	if err != nil || state == nil || state.Pool != p || state.Store == nil {
		t.Fatalf("reopening the installation failed: %v", err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.identity.IsZero() || !trace.users.After(trace.identity) ||
		time.Until(trace.users) > metaDBTimeout {
		t.Fatalf("identity deadline %v, account lookup deadline %v", trace.identity, trace.users)
	}
}
