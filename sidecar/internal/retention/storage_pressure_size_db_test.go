package retention

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

// The nightly performance gate failed because every pass read the size of the
// whole database, which makes Postgres look at each of its files. One cleaner
// runs its passes in turn, so there are no concurrent access tests.

func sizeCleaner(t *testing.T) (*Cleaner, *time.Time) {
	t.Helper()
	pool, _ := requireDB(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	c := New(pool, config.DefaultConfig(), noopLog)
	c.now = func() time.Time { return now }
	return c, &now
}

func TestDatabaseSizeIsReadOnceAnHourWhileThereIsRoom(t *testing.T) {
	c, now := sizeCleaner(t)
	first, err := c.databaseBytes(t.Context(), 1)
	if err != nil || first <= 0 {
		t.Fatalf("size = %d, %v", first, err)
	}
	const kept = 40 << 30
	_, at := c.size.last()
	c.size.set(kept, at) // tells a kept reading from a new one
	for _, step := range []struct {
		later time.Duration
		used  int64
		fresh bool
	}{
		{time.Minute, 1, false},
		{sizeReadingAge - time.Minute, 1, false},
		{sizeReadingAge, 1, true},
	} {
		start := *now
		c.size.set(kept, start)
		*now = start.Add(step.later)
		got, err := c.databaseBytes(t.Context(), step.used)
		if err != nil || (got != kept) != step.fresh {
			t.Errorf("after %s: %d %v, want a new reading: %v", step.later, got, err, step.fresh)
		}
	}
}

// Old history is only ever removed on the strength of a current reading, one
// that is no older than a normal cycle.
func TestAnOldSizeNeverAuthorizesRemoval(t *testing.T) {
	c, now := sizeCleaner(t)
	limit := c.cfg.SelfBudget.StorageLimit(1)
	c.size.set(1, now.Add(-sizeReadingCurrent))
	got, err := c.databaseBytes(t.Context(), limit)
	if err != nil || got <= 1 {
		t.Fatalf("at the limit the old size %d was used: %v", got, err)
	}
	c.size.set(1, now.Add(time.Second-sizeReadingCurrent))
	if got, err = c.databaseBytes(t.Context(), limit); err != nil || got != 1 {
		t.Fatalf("a current size was read again: %d %v", got, err)
	}
	c.size.set(1, now.Add(time.Hour)) // the clock went back
	if got, err = c.databaseBytes(t.Context(), 1); err != nil || got <= 1 {
		t.Fatalf("a reading from the future was used: %d %v", got, err)
	}
}

// Each pass runs on a copy of the cleaner. The reading has to outlive it, or
// every pass reads the size again.
func TestTheSizeOutlivesOnePass(t *testing.T) {
	c, now := sizeCleaner(t)
	cfg := config.DefaultConfig()
	cfg.SelfBudget.StorageMB = 1 // an empty sage schema is over this limit
	c.WithMonitoring(func() *config.Config { return cfg })
	c.RunOnce(t.Context())
	bytes, first := c.size.last()
	if bytes <= 0 || !first.Equal(*now) {
		t.Fatalf("a pass over the limit kept no size: %d at %s", bytes, first)
	}
	*now = now.Add(sizeReadingCurrent / 2)
	c.RunOnce(t.Context())
	if _, at := c.size.last(); !at.Equal(first) {
		t.Fatal("the next pass read the size of the whole database again")
	}
	*now = first.Add(sizeReadingCurrent)
	c.RunOnce(t.Context())
	if _, at := c.size.last(); !at.Equal(*now) {
		t.Fatal("a size older than a cycle was used over the limit")
	}
}
