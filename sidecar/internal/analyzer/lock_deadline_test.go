package analyzer

import (
	"testing"
	"time"
)

func TestLockDeadlineTracksOnlyEligibleWaits(t *testing.T) {
	now := time.Unix(100, 0)
	o := fixedObserver(15*time.Second, &now)
	c := LockChain{OldestWaitSince: now.Add(-52 * time.Second), TotalBlocked: 1}
	older := c
	older.OldestWaitSince = now.Add(-59 * time.Second)
	for _, ignored := range []LockChain{
		{TotalBlocked: 1}, {OldestWaitSince: c.OldestWaitSince},
		{TotalBlocked: 1, OldestWaitSince: c.OldestWaitSince, OnlyAdvisory: true},
		{TotalBlocked: 1, OldestWaitSince: c.OldestWaitSince, StrongWaitPID: 7},
	} {
		o.Record([]LockChain{ignored})
		if !o.AlertDeadline().IsZero() {
			t.Fatalf("scheduled irrelevant observation %+v", ignored)
		}
	}
	rev, active := o.Sample()
	if active {
		t.Fatal("unqualified wait counted as open")
	}
	o.Record([]LockChain{c, older})
	if got := o.AlertDeadline(); !got.Equal(now.Add(time.Second)) {
		t.Fatalf("wanted earliest waiter deadline, got %v", got)
	}
	if next, reached := o.Sample(); next != rev+1 || reached {
		t.Fatalf("got revision %d active %v", next, reached)
	}
	now = now.Add(time.Second)
	o.Record([]LockChain{older, c})
	if _, reached := o.Sample(); !reached || !o.AlertDeadline().Equal(now.Add(7*time.Second)) {
		t.Fatal("already mature wait masked the next one")
	}
	o.Record(nil)
	if _, reached := o.Sample(); reached || !o.AlertDeadline().IsZero() {
		t.Fatal("empty observation must cancel the deadline")
	}
}
