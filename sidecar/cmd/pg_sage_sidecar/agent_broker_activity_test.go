package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/agentguard/broker"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
	"github.com/pg-sage/sidecar/internal/api"
)

func TestAgentActivityPartialSnapshot(t *testing.T) {
	pool := &pgxpool.Pool{}
	resolve := func(_ context.Context, name string) (envbind.Database, error) {
		switch name {
		case "gone":
			return envbind.Database{}, envbind.ErrUnknownDatabase
		case "unbound":
			return envbind.Database{Name: name, Pool: pool}, nil
		}
		return envbind.Database{Name: name, Pool: pool, ID: "id-" + name}, nil
	}
	read := func(ctx context.Context, db broker.Target, r broker.ActivityRequest) (
		broker.Activity, error) {
		if _, ok := ctx.Deadline(); !ok || db.DatabaseID != "id-"+db.Name ||
			db.Pool != pool || r.PrincipalID != "one" || r.Limit != 3 {
			t.Errorf("unbounded or wrong read %+v %+v", db, r)
		}
		if db.Name == "broken" {
			return broker.Activity{}, errors.New("private error with connection details")
		}
		return broker.Activity{Database: db.Name, Sessions: []broker.Session{{PID: 39}}}, nil
	}
	names := []string{"broken", "gone", "orders", "unbound"}
	rd := activityScan{resolve: resolve, read: read}
	req := broker.ActivityRequest{PrincipalID: "one", Limit: 3}
	got, err := rd.fleet(context.Background(), names, req)
	want := []api.ActivityGap{{Database: "broken", Reason: "unavailable"},
		{Database: "gone", Reason: "unavailable"}, {Database: "unbound", Reason: "unbound"}}
	if err != nil || !reflect.DeepEqual(got.Gaps, want) || len(got.Items) != 1 ||
		got.Items[0].Database != "orders" || got.Items[0].Sessions[0].PID != 39 {
		t.Fatalf("snapshot %+v %v", got, err)
	}
}

func TestAgentActivityChangedRuntimeAndCancellation(t *testing.T) {
	var replacement atomic.Bool
	pool := &pgxpool.Pool{}
	resolve := func(_ context.Context, name string) (envbind.Database, error) {
		db := envbind.Database{Name: name, ID: "bound", Pool: pool}
		if replacement.Load() {
			db.Pool = &pgxpool.Pool{}
		}
		return db, nil
	}
	read := func(context.Context, broker.Target, broker.ActivityRequest) (broker.Activity, error) {
		replacement.Store(true)
		return broker.Activity{Database: "app"}, nil
	}
	rd := activityScan{resolve: resolve, read: read}
	req := broker.ActivityRequest{PrincipalID: "one"}
	got, err := rd.fleet(context.Background(), []string{"app"}, req)
	if err != nil || len(got.Items) != 0 || len(got.Gaps) != 1 ||
		got.Gaps[0].Database != "app" || got.Gaps[0].Reason != "unavailable" {
		t.Fatalf("trusted a replaced connection pool: %+v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err = rd.fleet(ctx, []string{"app"}, req)
	if !errors.Is(err, context.Canceled) || len(got.Items) != 0 {
		t.Fatalf("cancellation reported as ordinary coverage: %+v %v", got, err)
	}
	got, err = rd.fleet(context.Background(), nil, req)
	if err != nil || len(got.Gaps) != 0 || len(got.Items) != 0 {
		t.Fatalf("empty fleet invented data: %+v %v", got, err)
	}
}

func TestAgentActivityBoundedReads(t *testing.T) {
	pool := &pgxpool.Pool{}
	resolve := func(_ context.Context, name string) (envbind.Database, error) {
		return envbind.Database{Name: name, ID: name, Pool: pool}, nil
	}
	var now, peak atomic.Int32
	read := func(_ context.Context, db broker.Target, _ broker.ActivityRequest) (
		broker.Activity, error) {
		n := now.Add(1)
		defer now.Add(-1)
		for prev := peak.Load(); n > prev && !peak.CompareAndSwap(prev, n); prev = peak.Load() {
		}
		time.Sleep(4 * time.Millisecond)
		return broker.Activity{Database: db.Name}, nil
	}
	names := make([]string, 37)
	for i := range names {
		names[i] = fmt.Sprintf("db_%02d", i)
	}
	rd := activityScan{resolve: resolve, read: read}
	got, err := rd.fleet(context.Background(), names, broker.ActivityRequest{Limit: 1})
	if err != nil || peak.Load() > 4 || now.Load() != 0 || len(got.Items) != len(names) {
		t.Fatalf("wanted at most four in flight, all joined: %d %+v %v", peak.Load(), got, err)
	}
	for i, name := range names {
		if got.Items[i].Database != name {
			t.Errorf("order changed on completion: %q vs %q", got.Items[i].Database, name)
		}
	}
}
