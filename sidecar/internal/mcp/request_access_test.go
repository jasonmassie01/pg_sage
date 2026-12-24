package mcp

import (
	"context"
	"slices"
	"testing"
)

// Each call gets a fresh scoped view. No shared transport state is mutated.
func TestRequestAccessFollowsControlState(t *testing.T) {
	active := true
	s := NewServer(nil).WithDirectory(fleetOf("shop", "finance")).WithAccess(
		func(_ context.Context, _ Principal, name string) AccessState {
			if !active {
				return AccessStopped
			}
			if name == "finance" {
				return AccessHidden
			}
			return AccessAllowed
		})
	for _, p := range []Principal{{Kind: KindAgent}, {Kind: KindHuman, TokenID: "personal"}} {
		active = true
		ctx := WithPrincipal(t.Context(), p)
		scope, err := s.accessContext(ctx)
		if err != nil || !slices.Equal(s.permittedDatabaseNames(scope), []string{"shop"}) {
			t.Fatalf("incorrect view: %v", err)
		}
		other := "finance"
		if _, blocked := s.resolveDatabase(scope, &other, nil); blocked == nil {
			t.Fatal("hidden database exposed")
		}
		active = false
		for _, method := range []string{"tools/list", "tools/call", "resources/read"} {
			if _, blocked := s.dispatch(ctx, method, nil, requestMeta{}); blocked == nil ||
				blocked.Code != codeAgentStopped {
				t.Fatalf("%s did not respect stop: %v", method, blocked)
			}
		}
	}
}
