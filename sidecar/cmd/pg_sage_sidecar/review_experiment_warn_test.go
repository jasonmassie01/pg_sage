package main

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
)

// warnExperimentRuntime is a Deep Review runtime with clone experiments on, a
// priced database and a separate meta control database; pools stay unused.
func warnExperimentRuntime(t *testing.T, clone config.CloneProviderConfig) *databaseRuntime {
	t.Helper()
	open := func(db string) *pgxpool.Pool {
		p, err := pgxpool.New(context.Background(), "postgres://u@127.0.0.1:1/"+db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	oldMeta := globalMetaState
	t.Cleanup(func() { globalMetaState = oldMeta })
	globalMetaState = &metaDBState{Pool: open("meta")}
	c := config.DefaultConfig()
	c.Review.Enabled, c.Review.DeepReview.Enabled = true, true
	c.Review.DeepReview.CloneExperiments = true
	price := 1.5
	c.Cost.Rates = []config.CostRate{{Database: "orders", Currency: "USD",
		AsOf: "2026-12-01", ComputePerHour: &price}}
	clone.MaxCreatesPerHour = 2
	c.Clone = clone
	return &databaseRuntime{spec: databaseRuntimeSpec{Name: "orders", Pool: open("orders"),
		Scope: "test"}, cfg: c, workers: &sync.WaitGroup{}}
}

// A bad clone adapter setting keeps the generic stage reason but logs the
// underlying error once at WARN, not on every coordinator build.
func TestReviewExperimentLogsAdapterError(t *testing.T) {
	logs := captureLogs(t)
	experimentWarned.Delete("orders")
	t.Cleanup(func() { experimentWarned.Delete("orders") })
	rt := warnExperimentRuntime(t, config.CloneProviderConfig{Provider: "dle"})
	for range 3 {
		runner, reason := rt.reviewExperiment()
		if runner != nil || reason != "no configured clone adapter available" {
			t.Fatalf("experiment = (%v, %q), want the generic adapter reason", runner, reason)
		}
	}
	out := logs.String()
	if n := strings.Count(out, "DLE endpoint must be an absolute URL"); n != 1 ||
		!strings.Contains(out, "WARN") || !strings.Contains(out, `"orders"`) {
		t.Fatalf("logs = %q, want one WARN naming orders and the adapter error", out)
	}
}

// With no adapter configured there is nothing to warn about.
func TestReviewExperimentNoAdapterIsQuiet(t *testing.T) {
	logs := captureLogs(t)
	rt := warnExperimentRuntime(t, config.CloneProviderConfig{Provider: "none"})
	if runner, reason := rt.reviewExperiment(); runner != nil ||
		reason != "no configured clone adapter available" {
		t.Fatalf("experiment = (%v, %q)", runner, reason)
	}
	if out := logs.String(); strings.Contains(out, "WARN") {
		t.Fatalf("logs = %q, want no WARN without an adapter", out)
	}
}
