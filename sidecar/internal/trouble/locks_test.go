package trouble

import (
	"testing"
	"time"
)

func TestChangeChoiceCountsOnlyUnblockedWaiters(t *testing.T) {
	t.Parallel()
	input := []Edge{
		{1, 2, "public.orders", "AccessExclusiveLock"},
		{2, 3, "public.orders", "AccessShareLock"},
		{2, 4, "public.orders", "AccessShareLock"},
		{2, 5, "public.orders", "AccessShareLock"},
		{2, 6, "public.orders", "AccessShareLock"},
	}
	if d := Choose(1, input); d.PID != 2 || d.Frees != 4 {
		t.Fatalf("queue: %+v", d)
	}
	input = append(input, Edge{8, 4, "public.orders", "AccessExclusiveLock"})
	if d := Choose(1, input); d.Frees != 3 {
		t.Fatalf("multiple holders: %+v", d)
	}
	if d := Choose(1, input[:1]); d.PID != 0 {
		t.Fatalf("no backlog: %+v", d)
	}
	input[0].Mode = "ShareLock"
	if d := Choose(1, input); d.PID != 0 {
		t.Fatalf("compatible wait not freed: %+v", d)
	}
}

func TestRealWaitNotQueryAge(t *testing.T) {
	for _, tc := range []struct {
		seconds, n, strong int
		want               bool
	}{
		{60, 1, 0, true}, {59, 1, 0, false}, {700, 1, 1, false}, {61, 2, 1, true}, {61, 0, 0, false},
	} {
		if got := Alert(time.Duration(tc.seconds)*time.Second, tc.n, tc.strong); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}

func TestLockEpisodeHoldsUnknown(t *testing.T) {
	at := time.Unix(1700000000, 0)
	a := Episode{Database: "app", Kind: "stuck", Object: "public.orders", Last: at}
	b := a
	b.Last = at.Add(30 * time.Second)
	if !Match(a, b) {
		t.Fatal("changed holder opened duplicate")
	}
	b.Database = "another"
	if Match(a, b) {
		t.Fatal("crossed fleet scope")
	}
	b = a
	b.Last = at.Add(11 * time.Minute)
	if Match(a, b) {
		t.Fatal("merged stale episode")
	}
	a = Advance(a, Clean, at.Add(5*time.Second))
	a = Advance(a, Unknown, at.Add(6*time.Minute))
	if !a.CleanSince.IsZero() || a.Closed {
		t.Fatal("read error counted as clear")
	}
	a = Advance(a, Clean, at.Add(7*time.Minute))
	a = Advance(a, Clean, at.Add(8*time.Minute))
	if !a.Closed {
		t.Fatal("confirmed recovery did not end episode")
	}
}
