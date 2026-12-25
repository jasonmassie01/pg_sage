package experiment

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Only provisioning is simulated. The databases, receipts, identity checks,
// SQL, transaction rollback and teardown transitions are real. testdb drops
// the disposable database after assertions on the rolled-back clone.
type lab struct {
	dsn                   string
	age, actualAge        time.Duration
	createErr, destroyErr bool
	afterCreate           func()
	created, destroyed    atomic.Int32
}

func (l *lab) Describe(context.Context) (clone.Capability, error) {
	return clone.Capability{Kind: clone.KindBranch}, nil
}
func (l *lab) SnapshotAge(context.Context) (time.Duration, error) { return l.age, nil }
func (l *lab) Create(_ context.Context, s clone.CloneSpec) (clone.Clone, error) {
	l.created.Add(1)
	if !s.IncludeData || s.ResourceName == "" || l.createErr {
		return clone.Clone{}, errors.New("create: do_not_log")
	}
	if l.afterCreate != nil {
		l.afterCreate()
	}
	return clone.Clone{DSN: l.dsn, ID: s.ResourceName, CreatedFrom: time.Now().Add(-l.actualAge)}, nil
}
func (l *lab) Destroy(ctx context.Context, c clone.Clone) error {
	l.destroyed.Add(1)
	if ctx.Err() != nil || c.ID == "" || l.destroyErr {
		return errors.New("destroy: do_not_log")
	}
	return nil
}

type pair struct {
	runner                  *Runner
	provider                *lab
	live, isolated, control *pgxpool.Pool
}

func db(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func exec(t *testing.T, p *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := p.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) *pair {
	t.Helper()
	ctx := t.Context()
	prod := testdb.CreateDatabase(t, "stats_source")
	target := testdb.RestoreTargetDatabase(t, "stats_clone")
	live, isolated := db(t, prod), db(t, target)
	control := db(t, testdb.SkipUnlessLive(t))
	if err := schema.Bootstrap(ctx, control); err != nil {
		t.Fatal(err)
	}
	for _, pool := range []*pgxpool.Pool{live, isolated} {
		exec(t, pool, `CREATE TABLE public.events(status integer);
   INSERT INTO public.events SELECT CASE WHEN i%100<85 THEN 1
    WHEN i%100<95 THEN 0 ELSE i END FROM generate_series(1,12000) i;
   ALTER TABLE public.events ALTER COLUMN status SET STATISTICS 1;
   ANALYZE public.events(status)`)
	}
	cfg := live.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	readonly, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(readonly.Close)
	l := &lab{dsn: target}
	p, err := clone.NewReceiptingProvider(l, clone.NewReceiptStore(control), clone.ReceiptingConfig{
		Adapter: "stats_fixture", Scope: t.Name(), Purpose: clone.PurposeRehearsal, TTL: time.Hour,
		Rate: &clone.Rate{PerHour: 2, Currency: "USD",
			Source: "test fixture", AsOf: "2026-12-13"},
		MaxCreatesPerHour: 100, Lifetime: ctx,
		Deployment: func(context.Context) (string, error) {
			return "00000000-0000-4000-8000-00000000e270", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{Production: readonly, Database: "orders", Provider: p, Approved: true,
		Timeout: time.Minute, MaxAge: time.Hour}
	return &pair{r, l, live, isolated, control}
}

func (p *pair) verify(t *testing.T, r Result, status string, prior int) {
	t.Helper()
	var got string
	err := p.control.QueryRow(t.Context(),
		`SELECT status FROM sage.clone_instances WHERE id=$1`, r.ReceiptID).Scan(&got)
	if err != nil || got != status || p.provider.destroyed.Load() != 1 {
		t.Fatalf("receipt=%d state=%q destroyed=%d err=%v",
			r.ReceiptID, got, p.provider.destroyed.Load(), err)
	}
	for _, db := range []*pgxpool.Pool{p.live, p.isolated} {
		var v int
		err := db.QueryRow(t.Context(), `SELECT coalesce(attstattarget,-1) FROM pg_attribute
    WHERE attrelid='public.events'::regclass AND attname='status'`).Scan(&v)
		if err != nil || v != prior {
			t.Fatalf("post-experiment target %d, want %d: %v", v, prior, err)
		}
	}
}
