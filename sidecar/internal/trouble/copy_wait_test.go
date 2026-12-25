package trouble

import (
	"testing"
	"time"
)

func TestCopyWaitStartsAtFirstObservation(t *testing.T) {
	now := time.Now().UTC()
	a := CopyWaiter{PID: 4, Started: now.Add(-2 * time.Hour), Query: now.Add(-time.Hour)}
	b := a
	b.PID++
	var track CopyWatch
	check := func(elapsed int, known, want bool, wait ...CopyWaiter) {
		t.Helper()
		if got := track.Observe(now.Add(time.Duration(elapsed)*time.Second), wait, known); got != want {
			t.Fatalf("%ds waiters %+v active=%v", elapsed, wait, got)
		}
	}
	check(0, true, false, a)
	check(59, true, false, a)
	check(60, true, false, b)
	check(61, true, false, a, b)
	check(119, false, false)
	check(120, true, false, b)
	check(180, true, true, b)
	check(181, false, false)
	check(182, true, false, b)
	b.Query = now
	check(242, true, false, b)
	check(302, true, true, b)
	check(303, true, false)
	check(370, true, false, CopyWaiter{PID: 4})
}
