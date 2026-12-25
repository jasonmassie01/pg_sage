//go:build integration

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// A separate catalog isolates the scoped route and resets from concurrent reads.
func TestChecksUseOnlyApplicableEvidence(t *testing.T) {
	ctx := t.Context()
	db, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "askread"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = schema.Bootstrap(ctx, db); err != nil {
		t.Fatal(err)
	}
	c := checkReader{inst: &fleet.DatabaseInstance{Pool: db}, home: homeStatus{Name: "shop"}}
	if got := c.slow(ctx); !strings.Contains(got, "cannot see") {
		t.Fatalf("empty data: %q", got)
	}
	_, err = db.Exec(ctx, `INSERT INTO sage.notification_channels(name,type,databases)
 VALUES ('private','slack',ARRAY['billing']);
 INSERT INTO sage.notification_rules(channel_id,event,delivery_class)
 SELECT id,'*','page' FROM sage.notification_channels WHERE name='private';
 INSERT INTO sage.query_store(queryid,calls,total_exec_time,mean_exec_time)
 VALUES(1,1,10,10),(1,2,85,42.5),(2,1,10,10),(2,2,35,17.5),
 (3,1,0,0),(3,15,220,14),(3,1,15,15),(3,50,500,10)`)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.slow(ctx); !strings.Contains(got, "75.0%") {
		t.Fatalf("counter reset: %s", got)
	}
	if got := c.told(ctx); !strings.Contains(got, "No active") {
		t.Fatalf("scope leak: %q", got)
	}
	c.home.Name = "billing"
	if got := c.told(ctx); !strings.Contains(got, "local outage") {
		t.Fatalf("missing route: %q", got)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if got := c.told(done); !strings.Contains(got, "Could not check") {
		t.Fatalf("failed read: %q", got)
	}
}
