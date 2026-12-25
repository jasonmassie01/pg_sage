package collector

import (
	"testing"
	"time"
)

func TestDeadlockDayForgetsExpiredAndResetCounts(t *testing.T) {
	now := time.Now()
	n := int64(4)
	base := &Snapshot{CollectedAt: now}
	sample := func(prev *Snapshot, at time.Time, count *int64) *Snapshot {
		out := &Snapshot{CollectedAt: at, System: SystemStats{Interval: &SystemInterval{Deadlocks: count}}}
		markDeadlocks(prev, out)
		return out
	}
	first := sample(base, now.Add(time.Hour), &n)
	n = 1
	second := sample(first, now.Add(2*time.Hour), &n)
	if second.System.DeadlocksDay != 5 || first.System.DeadlocksDay != 4 {
		t.Fatal("snapshot mutation")
	}
	n = 0
	expired := sample(second, now.Add(25*time.Hour), &n)
	if expired.System.DeadlocksDay != 1 {
		t.Fatal(expired.System.DeadlocksDay)
	}
	reset := sample(second, now.Add(3*time.Hour), nil)
	if reset.System.DeadlocksDay != 0 || reset.System.DeadlocksKnown {
		t.Fatal("reset retained old evidence")
	}
}
