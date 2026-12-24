package api

import (
	"github.com/pg-sage/sidecar/internal/cases"
	"testing"
)

// Only one unambiguous, open, reviewed finding on this exact database.
func TestHomeSessionCandidateScope(t *testing.T) {
	t.Parallel()
	c := cases.Case{ID: "finding:shop:lock_chain:lock:pid:73", DatabaseName: "shop",
		State: cases.StateOpen, SourceType: cases.SourceFindingType, SourceIDs: []string{"42"},
		Evidence: []cases.Evidence{{Detail: map[string]any{"signal_generation": "v1:reviewed"}}}}
	if id, g := sessionCandidate(c); id != 42 || g != "v1:reviewed" {
		t.Fatalf("%d %s", id, g)
	}
	for _, edit := range []func(*cases.Case){
		func(c *cases.Case) { c.DatabaseName = "other" },
		func(c *cases.Case) { c.SourceIDs = []string{"42", "43"} },
		func(c *cases.Case) { c.SourceIDs = []string{"0"} },
		func(c *cases.Case) { c.State = "resolved" },
		func(c *cases.Case) { c.Evidence = nil },
		func(c *cases.Case) { c.SourceType = cases.SourceIncidentType },
	} {
		bad := c
		edit(&bad)
		if id, g := sessionCandidate(bad); id != 0 || g != "" {
			t.Fatalf("accepted %+v", bad)
		}
	}
}
