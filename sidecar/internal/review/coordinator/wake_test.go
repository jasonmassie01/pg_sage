package coordinator

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/querystore"
)

// A wake reads the hour that closed before it. The leader claims due work on
// its own tick, so a wake due before the rollup worker has written that hour
// finds no row, spends a call and waits again, every hour, until the budget
// runs out.
func TestScheduledWakeRunsAfterRollupIsDue(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	var settled time.Time
	if err := c.Pool.QueryRow(ctx, `SELECT now()`).Scan(&settled); err != nil {
		t.Fatal(err)
	}
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("claim: %+v %v", ep, err)
	}
	if err = ep.finish(ctx, "waiting_observation", "need samples"); err != nil {
		t.Fatal(err)
	}
	wake := *readEpisode(t, c, id, "waiting_observation").NextWake
	// compareHours at the wake reads the hour before the wake's own hour.
	read := wake.UTC().Truncate(time.Hour).Add(-time.Hour)
	current := settled.UTC().Truncate(time.Hour)
	if read.Before(current) || read.After(current.Add(time.Hour)) {
		t.Fatalf("wake %v reads %v, not the hour current at settlement %v", wake, read, current)
	}
	if ready := read.Add(time.Hour + querystore.RollupSettled); wake.Before(ready) {
		t.Fatalf("wake %v precedes the rollup of hour %v, ready at %v", wake, read, ready)
	}
}
