//go:build cloudlive

package main

import (
	"context"
	"crypto/tls"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/provider"
)

// Exercise a real HorizonDB endpoint with only a monitoring role. The test
// neither changes database state nor controls concurrent workloads. Malformed
// names, overrides and action policy transitions are covered offline.
func TestLiveHorizonDBIdentityAndReadiness(t *testing.T) {
	dsn := os.Getenv("SAGE_TEST_HORIZONDB_DATABASE_URL")
	if dsn == "" {
		t.Skip("SAGE_TEST_HORIZONDB_DATABASE_URL absent, live HorizonDB unverified")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid HorizonDB connection string")
	}
	cc := cfg.ConnConfig
	if !provider.IsHorizonDBHost(cc.Host) || cc.TLSConfig == nil ||
		cc.TLSConfig.InsecureSkipVerify || len(cc.Fallbacks) != 0 {
		t.Fatal("use a direct HorizonDB endpoint with sslmode=verify-full")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	p := liveReadOnlyPool(ctx, t, dsn)
	checkHorizonDBSession(ctx, t, p)
	got, err := detectCloudEnvContext(ctx, p)
	if err != nil || got != provider.HorizonDB {
		t.Fatalf("CHECK-HZ-02: expected HorizonDB, got %q (error=%t)", got, err != nil)
	}
	sqlOnly, err := newProviderDetector(p).detect(ctx)
	if err != nil || sqlOnly != got {
		t.Fatalf("SQL-only detection returned %q (error=%t), want %q", sqlOnly, err != nil, got)
	}
	t.Logf("CHECK-HZ-02: PASS provider=%s SQL-only=%s", got, sqlOnly)
	caps := fleet.CollectProviderCapabilities(ctx, p, got, nil)
	if caps.Provider != got || caps.ReadyForAutoSafe || len(caps.ActionFamilies) == 0 {
		t.Fatal("CHECK-HZ-03: unexpected readiness or missing action families")
	}
	for _, f := range caps.ActionFamilies {
		if f.Supported || f.Decision == executor.PolicyDecisionExecute {
			t.Fatalf("CHECK-HZ-03: enabled action %s on HorizonDB", f.ActionType)
		}
	}
	t.Logf("CHECK-HZ-03: PASS %d action families blocked", len(caps.ActionFamilies))
}

func checkHorizonDBSession(ctx context.Context, t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	// The HorizonDB monitor cannot inspect pg_stat_ssl. A gateway may
	// terminate TLS, so verify the authenticated connection on the client.
	conn, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire HorizonDB monitoring connection")
	}
	defer conn.Release()
	socket, ok := conn.Conn().PgConn().Conn().(*tls.Conn)
	if !ok {
		t.Fatal("no client TLS connection")
	}
	state := socket.ConnectionState()
	if !state.HandshakeComplete || len(state.VerifiedChains) == 0 ||
		state.ServerName != p.Config().ConnConfig.Host || state.Version < tls.VersionTLS12 {
		t.Fatal("incomplete or unverified HorizonDB TLS handshake")
	}
	const q = `SELECT pg_has_role(current_user, 'pg_monitor', 'MEMBER'),
        r.rolsuper OR r.rolcreatedb OR r.rolcreaterole,
        current_setting('transaction_read_only') = 'on',
        current_setting('server_version_num')::int
        FROM pg_catalog.pg_roles r WHERE r.rolname = current_user`
	var monitor, admin, readOnly bool
	var version int
	err = conn.QueryRow(ctx, q).Scan(&monitor, &admin, &readOnly, &version)
	if err != nil || !monitor || admin || !readOnly || version == 0 {
		t.Fatalf("CHECK-HZ-01: monitor=%t admin=%t readOnly=%t version=%d queryErr=%T",
			monitor, admin, readOnly, version, err)
	}
	t.Logf("CHECK-HZ-01: PASS monitor, read-only, client=%s PG=%d",
		tls.VersionName(state.Version), version)
}
