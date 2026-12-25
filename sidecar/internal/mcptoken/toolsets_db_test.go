package mcptoken_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/pg-sage/sidecar/internal/mcptoken"
)

func TestToolsetChangeIsVisibleToExistingKey(t *testing.T) {
	ctx := context.Background()
	store := mcptoken.NewStore(livePool(t))
	tok, err := store.Create(ctx, agentReq(uniq("toolsets")))
	if err != nil || !slices.Equal(tok.Toolsets, []string{"core"}) {
		t.Fatalf("default: %v %v", tok.Toolsets, err)
	}
	for _, bad := range [][]string{nil, {}, {"dba"}, {"core", "other"}, {"core", "core"}} {
		if _, err = store.SetToolsets(ctx, tok.ID, bad, mcptoken.Audit{}); !errors.Is(err, mcptoken.ErrInvalid) {
			t.Fatalf("accepted invalid toolsets %v: %v", bad, err)
		}
	}
	want := []string{"core", "incidents"}
	changed, err := store.SetToolsets(ctx, tok.ID, want, mcptoken.Audit{})
	if err != nil || changed.Secret != "" || !slices.Equal(changed.Toolsets, want) {
		t.Fatalf("update: %v %v", changed.Toolsets, err)
	}
	grant, err := store.Validate(ctx, tok.Secret)
	if err != nil || !slices.Equal(grant.Toolsets, want) || !slices.Equal(grant.Scopes, tok.Scopes) {
		t.Fatalf("grant: %v %v", grant.Toolsets, err)
	}
	if _, err = store.Revoke(ctx, tok.ID, "admin", mcptoken.Audit{}); err != nil {
		t.Fatalf("revocation: %v", err)
	}
	if _, err = store.SetToolsets(ctx, tok.ID, want, mcptoken.Audit{}); !errors.Is(err, mcptoken.ErrNotFound) {
		t.Fatalf("changed a revoked grant: %v", err)
	}
}

func TestToolsetStoreErrors(t *testing.T) {
	t.Parallel()
	store := mcptoken.NewStore(nil)
	_, err := store.SetToolsets(context.Background(), "bad", []string{"core"}, mcptoken.Audit{})
	if !errors.Is(err, mcptoken.ErrInvalid) {
		t.Errorf("invalid ID: %v", err)
	}
	_, err = store.SetToolsets(context.Background(), "00000000-0000-0000-0000-000000000000",
		[]string{"core"}, mcptoken.Audit{})
	if err == nil || errors.Is(err, mcptoken.ErrInvalid) {
		t.Errorf("missing database: %v", err)
	}
}
