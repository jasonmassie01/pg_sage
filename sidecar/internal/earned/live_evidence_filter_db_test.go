package earned

import (
	"context"
	"errors"
	"testing"
)

// A ledger read must distinguish a non-L2 recovery (no credit) from a
// rolled-back non-L2 recovery (unverified). Exercise the actual PostgreSQL
// reader. Concurrency for the rollback path lives in reconcile_incident_rollback_db_test.
func TestLiveEvidenceFiltersWithoutDroppingRollbackOrScope(t *testing.T) {
	f := newFixture(t)
	key := pairKey{FamilyWraparound, ClassFreeze}
	other := pairKey{FamilyWraparound, ClassVacuum}
	empty := pairKey{FamilyWAL, ClassWALBound}
	add := func(owner *fixture, class ActionClass, id int64, level Level, result, source string) {
		t.Helper()
		ok, err := owner.store.insertOutcome(owner.ctx, Outcome{Database: owner.db,
			Family: key.family, Class: class, ActionLogID: id, Level: level,
			Result: result, Source: source, Actor: "test", At: owner.clock.Now()})
		if err != nil || !ok {
			t.Fatalf("insert %s %s %d: new=%v error=%v", result, source, id, ok, err)
		}
	}
	add(f, key.class, 0, L1, ResultVerifiedRecovery, SourceExecutor)
	add(f, key.class, 0, L2, ResultVerifiedRecovery, SourceExecutor)
	add(f, key.class, 0, L2, ResultNotRecovered, SourceExecutor)
	add(f, key.class, 0, L1, ResultSafetyViolation, SourceExecutor)
	add(f, key.class, 0, L3, ResultHarmful, SourceExecutor)
	add(f, key.class, 0, L2, ResultUnverified, SourceExecutor)
	add(f, other.class, 0, L1, ResultHarmful, SourceExecutor)
	add(f, key.class, 41, L2, ResultVerifiedRecovery, SourceExecutor)
	add(f, key.class, 42, L1, ResultVerifiedRecovery, SourceExecutor)
	add(f, key.class, 43, L2, ResultVerifiedRecovery, SourceExecutor)
	add(f.sibling("billing"), key.class, 43, L2, ResultRejected, SourceRollback)
	add(newFixture(t), key.class, 43, L2, ResultRejected, SourceRollback)
	checkLiveEvidence(t, f, key, other, empty, Live{VerifiedL2: 3, HarmfulPair: 2, Unverified: 1})
	add(f, key.class, 41, L2, ResultRejected, SourceRollback)
	add(f, key.class, 42, L1, ResultRejected, SourceRollback)
	checkLiveEvidence(t, f, key, other, empty, Live{VerifiedL2: 2, HarmfulPair: 2, Unverified: 3})
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	got, err := f.store.LiveStats(ctx, key.family, key.class)
	if !errors.Is(err, context.Canceled) || got != (Live{}) {
		t.Fatalf("canceled read returned %+v, %v", got, err)
	}
}

func checkLiveEvidence(t *testing.T, f *fixture, key, other, empty pairKey, want Live) {
	t.Helper()
	grid, err := f.store.liveSet(f.ctx, []pairKey{other, empty, key})
	if err != nil || len(grid) != 3 || grid[key] != want || grid[empty] != (Live{}) ||
		grid[other] != (Live{HarmfulPair: 1}) {
		t.Fatalf("grid %v, error %v, want %v for %v and one harmful sibling", grid, err, want, key)
	}
	got, err := f.store.LiveStats(f.ctx, key.family, key.class)
	if err != nil || got != want {
		t.Fatalf("single %v, error %v, want %v", got, err, want)
	}
}
