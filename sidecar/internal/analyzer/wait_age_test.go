package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

// lockChainFindings converts detected lock chains into Finding values
// suitable for persistence and notification.
func lockChainFindings(
	chains []LockChain,
	lcCfg config.LockChainConfig,
	ownPID int,
) []Finding {
	return lockChainFindingsAt(chains, lcCfg, ownPID, time.Now())
}

func TestLockFindingsUseObservedWait(t *testing.T) {
	cfg := config.LockChainConfig{MinBlockedThreshold: 5, CriticalBlockedThreshold: 20}
	c := LockChain{RootBlockerPID: 99, RootBlockerState: "idle in transaction",
		RootBlockerSince: time.Now().Add(-time.Hour), TotalBlocked: 1,
		OldestWaitSince: time.Now().Add(-time.Second)}
	if xs := lockChainFindings([]LockChain{c}, cfg, 123); len(xs) > 0 {
		t.Fatal(xs)
	}
	c.OldestWaitSince = time.Now().Add(-time.Minute)
	if xs := lockChainFindings([]LockChain{c}, cfg, 123); len(xs) != 1 || xs[0].Severity != "critical" {
		t.Fatalf("one blocked session missed: %+v", xs)
	}
	c.StrongWaitPID = 8
	if xs := lockChainFindings([]LockChain{c}, cfg, 123); len(xs) > 0 {
		t.Fatalf("DDL alone: %+v", xs)
	}
}
