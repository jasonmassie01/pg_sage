package forecaster

import (
	"context"
	"testing"
	"time"
)

// The forecast reads finished days only, so their totals are read once a day.
// The Forecaster runs in one worker; TestConnectionLimit covers parallel runs.

func TestSystemDaysAreReadOnceADay(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	seedNullSizeDay(t, ctx, pool)
	today, err := sessionToday(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	h := &systemHistory{}
	noon := today.Add(12 * time.Hour)
	first, err := h.days(ctx, pool, 30, today, noon)
	if err != nil || len(first) < 7 {
		t.Fatalf("days = %d, %v", len(first), err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM sage.snapshots"); err != nil {
		t.Fatal(err)
	}
	again, err := h.days(ctx, pool, 30, today, noon.Add(time.Hour))
	if err != nil || len(again) != len(first) || again[0] != first[0] {
		t.Fatalf("the same day was read again: %d days, %v", len(again), err)
	}
	again[0].AvgDBSizeBytes = -1
	if kept, _ := h.days(ctx, pool, 30, today, noon); kept[0].AvgDBSizeBytes == -1 {
		t.Fatal("a caller changed the remembered days")
	}
	for name, get := range map[string]func() ([]DaySystemAgg, error){
		"next day": func() ([]DaySystemAgg, error) {
			return h.days(ctx, pool, 30, today.AddDate(0, 0, 1), noon.AddDate(0, 0, 1))
		},
		"other lookback": func() ([]DaySystemAgg, error) {
			return h.days(ctx, pool, 14, today, noon)
		},
	} {
		if got, err := get(); err != nil || len(got) != 0 {
			t.Errorf("%s: %d days, %v, want a new read", name, len(got), err)
		}
	}
}

// A snapshot taken just before midnight can arrive just after it.
func TestTheFirstMinutesOfADayAreNotRemembered(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	seedNullSizeDay(t, ctx, pool)
	today, err := sessionToday(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	h := &systemHistory{}
	got, err := h.days(ctx, pool, 30, today, today.Add(time.Minute))
	if err != nil || len(got) == 0 {
		t.Fatalf("days = %d, %v", len(got), err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM sage.snapshots"); err != nil {
		t.Fatal(err)
	}
	got, err = h.days(ctx, pool, 30, today, today.Add(settleTime))
	if err != nil || len(got) != 0 {
		t.Fatalf("the read of the first minutes was kept: %d days, %v", len(got), err)
	}
}

func TestAFailedReadIsNotRemembered(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	seedNullSizeDay(t, ctx, pool)
	today, err := sessionToday(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	h := &systemHistory{}
	if _, err := h.days(cancelled(t), pool, 30, today, today.Add(time.Hour)); err == nil {
		t.Fatal("a cancelled read returned no error")
	}
	got, err := h.days(ctx, pool, 30, today, today.Add(time.Hour))
	if err != nil || len(got) < 7 {
		t.Fatalf("after a failed read: %d days, %v", len(got), err)
	}
}

func cancelled(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}
