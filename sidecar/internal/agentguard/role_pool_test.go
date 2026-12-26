package agentguard

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Only the unfreeze moves to the role pool. A kill keeps the pool that is
// already connected. Pure functions: no concurrent access tests.
func TestAnUnfreezeUsesTheRolePool(t *testing.T) {
	read, role := &pgxpool.Pool{}, &pgxpool.Pool{}
	both := KillTarget{Name: "shop", Pool: read, RolePool: role}
	if got := both.forRoles(); got.Pool != role || got.Name != "shop" {
		t.Fatalf("role target = %+v", got)
	}
	if both.Pool != read || both.signalPool() != read {
		t.Fatal("the kill moved to the role pool")
	}
	if got := (KillTarget{Pool: read}).forRoles(); got.Pool != read {
		t.Fatal("without a role pool the target lost its own")
	}
}
