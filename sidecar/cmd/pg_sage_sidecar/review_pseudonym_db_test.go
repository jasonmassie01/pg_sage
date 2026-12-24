package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
)

// Deep Review hashes identifiers with the install's pseudonym key, which
// lives in the control database: in meta mode the meta database, never a
// monitored member.
func TestDeepCoordinatorPseudonymKeyUsesControlPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	meta := clusterPool(t, ctx, "pseudo_meta")
	rt := reviewRuntime(t, ctx, "pseudo_member", true)
	oldCfg, oldMeta := cfg, globalMetaState
	t.Cleanup(func() { cfg, globalMetaState = oldCfg, oldMeta })
	cfg = config.DefaultConfig()
	cfg.Mode, cfg.EncryptionKey = "meta", "deep-review-pseudonym-test-passphrase"
	keys, err := controlKeysFor(ctx, meta, cfg.EncryptionKey)
	if err != nil || keys == nil || keys.kr == nil {
		t.Fatalf("meta keys: %+v %v", keys, err)
	}
	globalMetaState = &metaDBState{Pool: meta, Keys: keys}
	rt.spec.ControlPool = meta
	rt.cfg.Review.DeepReview.Enabled, rt.cfg.Review.HashIdentifiers = true, true
	review := llm.New(&config.LLMConfig{Enabled: true, Endpoint: "http://127.0.0.1:9",
		APIKey: "test", Model: "review-model"}, nil)
	rt.llmManager = llm.NewManager(nil, nil, false).WithReview(review)
	got := rt.deepCoordinator().PseudonymKey
	want := workloadPseudonymKey(meta)
	if len(got) == 0 || !bytes.Equal(got, want) {
		t.Fatalf("coordinator pseudonym key = %x, want the meta database's %x", got, want)
	}
	var memberKeys int
	err = rt.spec.Pool.QueryRow(ctx,
		`SELECT count(*) FROM sage.workload_pseudonym_key`).Scan(&memberKeys)
	if err != nil || memberKeys != 0 {
		t.Fatalf("member database pseudonym keys = %d (%v), want none", memberKeys, err)
	}
}
