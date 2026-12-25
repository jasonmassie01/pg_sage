//go:build integration

package main

import (
	"errors"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func TestSecretWriteAfterKeyLossLeavesCiphertextUntouched(t *testing.T) {
	dir := t.TempDir()
	p := freshSecretsFixture(t, dir)
	ctx := t.Context()
	startWithDataDir(t)
	if err := initConfigSecrets(ctx, p); err != nil {
		t.Fatal(err)
	}
	cs := store.NewConfigStore(p)
	if err := cs.SetOverride(ctx, "llm.api_key", "sample", 0, 0); err != nil {
		t.Fatal(err)
	}
	before := storedConfigValue(t, p, "llm.api_key")
	if err := os.Remove(filepath.Join(dir, encryptionKeyFileName)); err != nil {
		t.Fatal(err)
	}
	resetSecretsAtRest()
	cfg = config.DefaultConfig()
	cfg.Mode, cfg.DataDir = "standalone", dir
	startWithDataDir(t)
	if err := initConfigSecrets(ctx, p); err != nil {
		t.Fatal(err)
	}
	err := store.NewConfigStore(p).SetOverride(ctx, "llm.api_key", "replacement", 0, 0)
	if !errors.Is(err, store.ErrKeyMissing) || storedConfigValue(t, p, "llm.api_key") != before {
		t.Fatalf("secret changed after loss: %v", err)
	}
}
