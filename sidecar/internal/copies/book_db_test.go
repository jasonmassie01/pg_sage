package copies_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/copies"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestPersistAndRetireAbsentCopy(t *testing.T) {
	dsn := testdb.CreateDatabase(t, "copy_seen")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s, err := copies.Record(ctx, pool, "postgres", 35)
	if err != nil || !s.Unknown {
		t.Fatalf("first read: %+v / %v", s, err)
	}
	k := copies.Key{Kind: "standby", Name: "copy", Addr: "local"}
	_, err = pool.Exec(ctx, `INSERT INTO sage.copy_seen(kind,name,addr,first_seen,last_seen,
 known,gone) VALUES ('standby','copy','local',now()-interval '1 hour',
 now()-interval '15 minutes',true,true)`)
	if err != nil {
		t.Fatal(err)
	}
	if err = copies.Retire(ctx, pool, k, "user:1"); err != nil {
		t.Fatal(err)
	}
	if err = copies.Retire(ctx, pool, k, "user:1"); !errors.Is(err, copies.ErrNotFound) {
		t.Fatalf("stale retirement: %v", err)
	}
	var actor string
	err = pool.QueryRow(ctx, "SELECT actor FROM sage.copy_retirements WHERE name='copy'").Scan(&actor)
	if err != nil || actor != "user:1" {
		t.Fatalf("audit: %q / %v", actor, err)
	}
}
