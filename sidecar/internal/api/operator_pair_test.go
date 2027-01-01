//go:build pg19pair

package api

import (
	"context"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

const (
	opSource = "astra_operator_source"
	opPeer   = "astra_operator_peer"
)

type opIdentity struct {
	name  string
	major int
	id    string
}

type opDatabase struct {
	opIdentity
	pool *pgxpool.Pool
	ctx  context.Context
}

type opServer struct {
	opIdentity
	admin *pgx.Conn
	cfg   *pgxpool.Config
}

// Check both supplied endpoints before this test opens either one.
func opEndpoint(t *testing.T, key, port string) *pgxpool.Config {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(key))
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Host != "127.0.0.1:"+port || u.RawQuery != "sslmode=disable" ||
		u.Fragment != "" || len(u.Path) < 2 {
		t.Fatalf("expected the disposable loopback endpoint on %s", port)
	}
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatalf("invalid paired job configuration on %s", port)
	}
	c := cfg.ConnConfig
	if c.Host != "127.0.0.1" || strconv.Itoa(int(c.Port)) != port ||
		c.Database != strings.TrimPrefix(u.Path, "/") {
		t.Fatalf("resolved endpoint changed on %s", port)
	}
	return cfg
}

func opStamp(t *testing.T, row pgx.Row) opIdentity {
	t.Helper()
	var stamp opIdentity
	if err := row.Scan(&stamp.name, &stamp.major, &stamp.id); err != nil {
		t.Fatalf("read paired database identity: %T", err)
	}
	if n, err := strconv.ParseUint(stamp.id, 10, 64); err != nil || n == 0 {
		t.Fatal("expected a system identifier on each paired server")
	}
	return stamp
}

const opIdentitySQL = `SELECT current_database(),
    current_setting('server_version_num')::int / 10000, system_identifier::text
    FROM pg_catalog.pg_control_system()`

func opConnect(t *testing.T, ctx context.Context, cfg *pgxpool.Config) opServer {
	t.Helper()
	admin, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect to paired server on %d: %T", cfg.ConnConfig.Port, err)
	}
	t.Cleanup(func() {
		if err := admin.Close(context.Background()); err != nil {
			t.Errorf("close paired server: %T", err)
		}
	})
	stamp := opStamp(t, admin.QueryRow(ctx, opIdentitySQL))
	if stamp.name != cfg.ConnConfig.Database {
		t.Fatal("controller database changed")
	}
	return opServer{stamp, admin, cfg}
}

// Use empty template0 databases. Shared extra fixtures install other extensions.
func (s opServer) fresh(t *testing.T, ctx context.Context, name string) opDatabase {
	t.Helper()
	create := "CREATE DATABASE astra_operator_source TEMPLATE template0"
	drop := "DROP DATABASE astra_operator_source"
	if name == opPeer {
		create = "CREATE DATABASE astra_operator_peer TEMPLATE template0"
		drop = "DROP DATABASE astra_operator_peer"
	} else if name != opSource {
		t.Fatal("unexpected fixture name")
	}
	if _, err := s.admin.Exec(ctx, create); err != nil {
		t.Fatalf("create empty PG%d database %s: %T", s.major, name, err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := s.admin.Exec(cleanup, drop); err != nil {
			t.Errorf("drop only the created database %s: %T", name, err)
		}
	})
	cfg := s.cfg.Copy()
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open %s: %T", name, err)
	}
	t.Cleanup(pool.Close)
	stamp := opStamp(t, pool.QueryRow(ctx, opIdentitySQL))
	if stamp != (opIdentity{name, s.major, s.id}) {
		t.Fatal("new database identity differs from the designated paired server")
	}
	return opDatabase{stamp, pool, ctx}
}

func opDatabases(t *testing.T) (int, opDatabase, opDatabase) {
	t.Helper()
	if testdb.FixtureTemplate() != "template0" {
		t.Fatal("operator readback requires a disposable paired job")
	}
	first := opEndpoint(t, testdb.EnvName, "56041")
	second := opEndpoint(t, "ASTRA_UPGRADE_PEER", "56042")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	a, b := opConnect(t, ctx, first), opConnect(t, ctx, second)
	primary := a.major
	if a.id == b.id || strconv.Itoa(primary) != os.Getenv("PG_MAJOR") {
		t.Fatal("expected distinct clusters and the selected primary major")
	}
	if primary == 19 && b.major == 18 {
		a, b = b, a
	}
	if a.major < 14 || a.major > 18 || b.major != 19 {
		t.Fatalf("unexpected primary and peer versions in PG%d job", primary)
	}
	return primary, a.fresh(t, ctx, opSource), b.fresh(t, ctx, opPeer)
}
