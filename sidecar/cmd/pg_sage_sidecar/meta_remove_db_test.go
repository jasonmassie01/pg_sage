package main

import (
	"context"
	"testing"
)

func TestMetaDeletionMustRecheckUnderLifecycleLock(t *testing.T) {
	state, input, userID := metaLifecycleFixture(t)
	prepareMetaGlobals(t)
	ctx := context.Background()
	input.Name = "old-before-remove"
	rec, err := applyMetaDatabaseCreate(ctx, fleetMgr, state, input, userID)
	if err != nil || rec == nil {
		t.Fatalf("create: %v", err)
	}
	deleteDatabaseOnCleanup(t, state, rec.ID)
	// Simulate another admin completing an edit between the handler lookup and detach.
	input.Name = "new-before-remove"
	moved, err := applyMetaDatabaseUpdate(ctx, fleetMgr, state, rec.ID, *rec, input)
	if err != nil || moved == nil || moved.Name != input.Name {
		t.Fatalf("replace: %v", err)
	}
	before := fleetMgr.GetInstance(input.Name)
	assertManagedRuntime(t, before, rec.ID, input.Name)
	if err := applyMetaDatabaseDelete(ctx, fleetMgr, state, rec.ID, *rec); err == nil {
		t.Error("removed the replacement from a stale request")
	}
	row, err := state.Store.Get(ctx, rec.ID)
	if err != nil || row.Name != input.Name || fleetMgr.GetInstance(input.Name) != before {
		t.Fatalf("replacement lost after stale request: %v", err)
	}
	if err := before.Pool.Ping(ctx); err != nil {
		t.Fatalf("replacement was drained: %v", err)
	}
	if err := applyMetaDatabaseDelete(ctx, fleetMgr, state, moved.ID, *moved); err != nil {
		t.Fatal(err)
	}
	if fleetMgr.GetInstance(input.Name) != nil || before.Pool.Ping(ctx) == nil {
		t.Fatal("confirmed removal left a live runtime")
	}
}
