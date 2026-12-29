package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/startup"
)

// Publish after the real query has produced its row, before ReadSubscription
// returns it. Use a separate untraced observer for fixture setup and checks.
type cadenceReadTrace struct {
	analyzer int
	fired    atomic.Bool
	applied  chan error
}

type cadenceQuery struct{}

func (tr *cadenceReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "JOIN pg_catalog.pg_subscription s ON s.oid=") &&
		strings.Contains(data.SQL, "FROM sage.findings f") {
		return context.WithValue(ctx, cadenceQuery{}, true)
	}
	return ctx
}

func (tr *cadenceReadTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryEndData) {
	if ctx.Value(cadenceQuery{}) != true || !tr.fired.CompareAndSwap(false, true) {
		return
	}
	if data.Err != nil {
		tr.applied <- data.Err
		return
	}
	next := configController.Desired()
	next.Config.Collector.IntervalSeconds = 30
	next.Config.Analyzer.IntervalSeconds = tr.analyzer
	result, err := configController.Apply(ctx, next.Generation, next.Config)
	if err == nil && result.ComponentStatus[config.MonitoringOwner] != "applied" {
		err = fmt.Errorf("monitoring change was not accepted: %v", result.ComponentStatus)
	}
	tr.applied <- err
}

func (tr *cadenceReadTrace) check(t *testing.T) {
	t.Helper()
	select {
	case err := <-tr.applied:
		if err != nil {
			t.Fatalf("publish during subscriber read: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no subscription read reached the interval change")
	}
	active := configController.Active().Config
	if active.Collector.IntervalSeconds != 30 || active.Analyzer.IntervalSeconds != tr.analyzer {
		t.Fatal("the read did not overlap the requested interval change")
	}
}

func newCadenceRead(t *testing.T, tr *cadenceReadTrace, legacy bool) *cadenceReload {
	t.Helper()
	f := newCadenceFixture(t, 120)
	r := &cadenceReload{cadenceFixture: f, clock: &cadenceRetryClock{MemoryStore: f.store},
		dispatcher: sharedNotifyDispatcher(f.db)}
	r.dispatcher.UseOutbox(r.clock)
	if legacy {
		r.captureLegacy(t)
		configController = config.NewConfigController(cfg, nil, &config.MonitorSettings{})
	}
	p := f.db.Config()
	p.ConnConfig.Tracer = tr
	reader, err := pgxpool.NewWithConfig(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	disabled := false
	member := config.DatabaseConfig{Name: "orders", LLMEnabled: &disabled}
	spec := databaseRuntimeSpec{Scope: "fleet", Name: member.Name, Config: member, Pool: reader,
		ControlPool: f.db, Parent: t.Context()}
	rt := newDatabaseRuntime(spec, &startup.CheckResult{PGVersionNum: detectPGVersion(f.db)})
	t.Cleanup(func() { rt.cancel(); rt.workers.Wait() })
	if rt.dispatcher != r.dispatcher {
		t.Fatal("lost shared notification controller")
	}
	if legacy {
		rt.startMonitorExtensions()
	}
	r.key, r.id = r.observe(t)
	return r
}

func TestSubscriptionCadenceDuringRead(t *testing.T) {
	for _, route := range []string{"queue", "legacy"} {
		for _, mode := range []string{"tighten", "one_unchanged", "fresh"} {
			t.Run(route+"/"+mode, func(t *testing.T) {
				tr := &cadenceReadTrace{analyzer: 30, applied: make(chan error, 1)}
				if mode == "one_unchanged" {
					tr.analyzer = 120
				}
				r := newCadenceRead(t, tr, route == "legacy")
				if mode == "fresh" {
					r.renew(t)
				}
				if route == "legacy" {
					tr.check(t)
					r.checkLegacyRead(t, mode == "tighten")
					return
				}
				r.submit(t)
				if mode == "tighten" {
					r.checkRoute(t, "pending", 0)
					r.renew(t)
					r.clock.advance = 31 * time.Second
				}
				r.checkRoute(t, "sent", 1)
				tr.check(t)
				r.checkRoute(t, "sent", 1)
			})
		}
	}
}

func (r *cadenceReload) checkLegacyRead(t *testing.T, hold bool) {
	t.Helper()
	if hold {
		r.awaitLog(t, r.id, "deferred", "subscription_check", false)
		if r.calls.Load() != 0 {
			t.Fatal("old observation reached the sink")
		}
		r.renew(t)
	}
	r.awaitLog(t, r.id, "sent", "webhook:local", hold)
	if r.calls.Load() != 1 {
		t.Fatalf("wanted one verified delivery, got %d", r.calls.Load())
	}
}
