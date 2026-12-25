//go:build integration

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/schema"
)

func TestEmptyInstallRenewsLostGeneratedKeyWithPublicHistory(t *testing.T) {
	dir := t.TempDir()
	p := freshSecretsFixture(t, dir)
	ctx := t.Context()
	if _, err := p.Exec(ctx, `TRUNCATE sage.evidence_signing_key, sage.workload_pseudonym_key,
  sage.fleet_leader_lease, sage.retired_key`); err != nil {
		t.Fatal(err)
	}
	startWithDataDir(t)
	if err := initConfigSecrets(ctx, p); err != nil {
		t.Fatal(err)
	}
	old, err := schema.ReadGeneratedKeyID(ctx, p)
	if err != nil || old == "" {
		t.Fatalf("no key: %v", err)
	}
	if key := evidenceSigner(cfg, p); len(key.key) == 0 {
		t.Fatal("no signing key")
	}
	if err := os.Remove(filepath.Join(dir, encryptionKeyFileName)); err != nil {
		t.Fatal(err)
	}
	resetSecretsAtRest()
	cfg = config.DefaultConfig()
	cfg.DataDir = dir
	startWithDataDir(t)
	startupKeys.production = true
	if err := initConfigSecrets(ctx, p); err != nil {
		t.Fatal(err)
	}
	now, err := schema.ReadGeneratedKeyID(ctx, p)
	if err != nil || now == "" || now == old {
		t.Fatalf("key not renewed: %v", err)
	}
	if key := evidenceSigner(cfg, p); len(key.key) == 0 {
		t.Fatal("no new signing key")
	}
	var active, retired int
	err = p.QueryRow(ctx, `SELECT count(*) FILTER(WHERE retired_at IS NULL),
   count(*) FILTER(WHERE retired_at IS NOT NULL AND public_key IS NOT NULL)
   FROM sage.retired_key WHERE purpose='evidence'`).Scan(&active, &retired)
	if err != nil || active != 1 || retired != 1 {
		t.Fatalf("active %d, retired %d: %v", active, retired, err)
	}
}
