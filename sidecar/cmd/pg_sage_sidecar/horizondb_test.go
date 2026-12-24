package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/config"
)

const horizonRW = "shop.rw.abc123.eastus.horizondb.azure.com"

// Host classification is stateless. The credential spy below is process-global,
// so tests that use it run serially.
func TestHorizonDBHosts(t *testing.T) {
	const suffix = ".horizondb.azure.com"
	for _, host := range []string{
		horizonRW, " POOL-1.SHOP.RO.ABC123.EASTUS.HORIZONDB.AZURE.COM. ",
		"rw.abc123.eastus.privatelink" + suffix, "pool.ro.abc123.eastus.privatelink" + suffix,
		strings.Repeat("a", 63) + suffix,
	} {
		if got := hostedProviderFromHost(host); got != "horizondb" {
			t.Errorf("provider for %q = %q, want horizondb", host, got)
		}
	}
	for _, host := range []string{
		"", suffix, "horizondb.azure.com", "privatelink" + suffix, "shophorizondb.azure.com",
		"db." + suffix, "-db" + suffix, "db-" + suffix, "db_x" + suffix, "db\x00x" + suffix,
		"user@" + horizonRW, horizonRW + ":5432", horizonRW + "..", horizonRW + ".example",
		"db/" + horizonRW, "db,other" + suffix, strings.Repeat("x", 64) + suffix,
		strings.Repeat(strings.Repeat("x", 59)+".", 4) + horizonRW,
	} {
		if got := hostedProviderFromHost(host); got != "" {
			t.Errorf("invalid host %q classified as %q", host, got)
		}
	}
}

func horizonPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://u@"+horizonRW+"/test?pool_min_conns=0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestHorizonDBIdentityPrecedesSQLAndOverride(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // any attempt at SQL would return context.Canceled
	got, err := detectCloudEnvContext(ctx, horizonPool(t))
	if got != "horizondb" || err != nil {
		t.Fatalf("host detection = %q, %v", got, err)
	}
	for _, override := range []string{"azure", "self-managed"} {
		if kept, note := resolveProviderOverride(got, override); kept != got || note == "" {
			t.Errorf("override %q returned %q, %q", override, kept, note)
		}
	}
}

func TestHorizonDBRejectsFlexibleServerEvenWithStaleAzureConfig(t *testing.T) {
	loads := stubAzureCredential(t, "", errors.New("unexpected credential lookup"))
	cfg := azureCfg(adviceSubscription, "rg", "other-server")
	deps := defaultCloudDeps()
	pool := horizonPool(t)
	for _, name := range []string{"horizondb", "azure"} {
		adapter, note := azureManagedConfig(cfg, name, horizonRW)
		if adapter != nil || !strings.Contains(note, "guidance-only") ||
			!strings.Contains(strings.ToLower(note), "horizondb") {
			t.Errorf("%s: adapter %T, note %q", name, adapter, note)
		}
		rt, resolver := cloudTelemetryFor(t.Context(), cfg, name, horizonRW, "test", true,
			config.CloudResourceConfig{}, deps)
		if rt != nil || resolver != nil {
			t.Errorf("%s: unexpected Azure telemetry or parameter resolver", name)
		}
		target := adviceTarget{provider: name, host: horizonRW, database: "test", pool: pool}
		if sources, _ := providerAdviceSources(cfg, target, deps, ""); len(sources) != 0 {
			t.Errorf("%s: attached %d unexpected advice sources", name, len(sources))
		}
	}
	if *loads != 0 {
		t.Fatalf("loaded ARM credentials %d times for HorizonDB", *loads)
	}
}

func TestHorizonDBRejectsFlexibleRestore(t *testing.T) {
	loads := stubAzureCredential(t, "", errors.New("unexpected credential lookup"))
	p, err := azureRestoreProvider(azureRestoreCfg(), horizonPool(t))
	if p != nil || !errors.Is(err, clone.ErrNotAzureFlexibleServer) || *loads != 0 {
		t.Fatalf("restore %T, error %v, credential loads %d", p, err, *loads)
	}
}
