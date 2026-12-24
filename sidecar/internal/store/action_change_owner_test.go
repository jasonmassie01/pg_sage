package store

import (
	"testing"
	"time"
)

func TestRunningWorkerCannotBeReclaimed(t *testing.T) {
	ctx := WithChangeOwner(t.Context())
	previous := ctx.Value(changeOwnerKey{}).(string)
	finish := KeepChangeActive(ctx)
	defer finish()
	store := new(ActionStore)
	// A nil pool proves no UPDATE was attempted against a live local worker.
	ok, err := store.ReclaimChange(WithChangeOwner(ctx), 1, time.Now().Add(-time.Hour), previous)
	if ok || err != nil {
		t.Fatalf("claimed local worker: %t %v", ok, err)
	}
	if ok, err = store.ReclaimChange(t.Context(), 1, time.Now(), previous); ok || err == nil {
		t.Fatal("missing owner accepted")
	}
	finish()
	if _, active := runningChanges.Load(previous); active {
		t.Fatal("finished worker still marked active")
	}
}
