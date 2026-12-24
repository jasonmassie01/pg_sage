package coordinator

import (
	"slices"
	"testing"
	"time"
)

// The Investigation view renders stages as listed. Alphabetical order put the
// decision before the discovery it used and history_10 before history_2.
func TestReadViewStagesInExecutionOrder(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("claim: %+v %v", ep, err)
	}
	order := []string{"grade", "discovery", "pack", "history_2", "history_10", "decision"}
	start := time.Now().Add(-time.Minute)
	for i, name := range order {
		at := start.Add(time.Duration(i) * time.Second)
		if err = ep.stage(ctx, at, name, "done", "", i); err != nil {
			t.Fatal(err)
		}
	}
	v := readEpisode(t, c, id, "investigating")
	var got []string
	for _, s := range v.Stages {
		got = append(got, s.Name)
	}
	if !slices.Equal(got, order) {
		t.Fatalf("stages listed as %v, ran as %v", got, order)
	}
}
