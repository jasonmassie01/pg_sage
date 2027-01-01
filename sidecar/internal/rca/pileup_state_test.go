package rca

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// The ticker integration covers persistence and delivery. These exercise
// fresh observations that have no relation (transaction-ID waits) or race.
func TestOnCallTransactionWaits(t *testing.T) {
	t.Parallel()
	obs := analyzer.NewLockChainObserver(15 * time.Second)
	tick := NewLockChainTicker(testEngine(), nil, nil, 15*time.Second, noopTestLog)
	names := []string{"overnight"}
	tick.WatchWaits(obs, names...)
	names[0] = "changed"
	row := noticeQueue(35, 4)
	row.LockedRelation, row.LockedRelations, row.TotalRelations = "", nil, 0
	record := func(q analyzer.LockChain, twice bool) []Incident {
		before, _ := obs.Sample()
		obs.Record([]analyzer.LockChain{q})
		if twice {
			obs.Record([]analyzer.LockChain{q})
		}
		return tick.withPileups(t.Context(), before, nil)
	}
	protected := row
	protected.Protected = true
	custom := row
	custom.RootBlockerApp = "OVERNIGHT worker"
	if len(record(row, true))+len(record(protected, false))+len(record(custom, false)) != 0 {
		t.Fatal("stale or excluded work opened an early page")
	}
	got := record(row, false)
	if len(got) != 1 || !strings.Contains(got[0].RootCause, "4 sessions") ||
		len(got[0].AffectedObjects) != 0 || len(blockerLinks(got[0])) != 0 {
		t.Fatalf("expected an unnamed lock queue: %+v", got)
	}
	f := chainFinding(1201, 4, 1, "active")
	f.Detail["locked_relation"] = ""
	next := tick.eng.ObserveLockChains(t.Context(), []analyzer.Finding{f})
	if len(next) != 1 || next[0].ID != got[0].ID || len(blockerLinks(next[0])) != 1 {
		t.Fatalf("new identity for same row-lock queue: %+v", next)
	}
}
