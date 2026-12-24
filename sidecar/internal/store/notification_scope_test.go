//go:build integration

package store

import (
	"slices"
	"testing"
)

func TestChannelScopeRoundTripPreservingOmittedScope(t *testing.T) {
	pool, ctx := recStorePool(t)
	ns := NewNotificationStore(pool, nil)
	id := lastDeliveryChannel(t, ns, ctx, "scope-example")
	ch, err := ns.GetChannel(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"orders", "shop"}
	if err := ns.UpdateChannelFor(ctx, id, ch.Name, ch.Config, true, names); err != nil {
		t.Fatal(err)
	}
	if err := ns.UpdateChannel(ctx, id, ch.Name, ch.Config, false); err != nil {
		t.Fatal(err)
	}
	if row := listingByID(t, ns, ctx)[id]; !slices.Equal(row.Databases, names) || row.Enabled {
		t.Fatalf("scope lost %+v", row.Databases)
	}
	if err := ns.UpdateChannelFor(ctx, id, ch.Name, ch.Config, true, []string{}); err != nil {
		t.Fatal(err)
	}
	row, err := ns.GetChannel(ctx, id)
	if err != nil || !row.Enabled || len(row.Databases) != 0 {
		t.Fatalf("failed to restore all databases: %v", err)
	}
}
