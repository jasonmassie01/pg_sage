package main

import (
	"github.com/pg-sage/sidecar/internal/config"
	"testing"
)

// No clock or provider mock. None of the binaries may create a recurring
// fleet triage job, including on installations with the old keys set.
func TestFleetTriageHasNoRuntimeEntrypoint(t *testing.T) {
	for _, id := range []string{"startReviewFleet", "reviewFleetTriageModel", "reviewFleetLoop"} {
		if users := identifierUsers(t, id); len(users) != 0 {
			t.Errorf("retired monthly model pass %s is reachable from %v", id, users)
		}
	}
	c := &config.Config{}
	if retiredFleetReport(c) {
		t.Fatal("default configuration generated a retirement notice")
	}
	c.Review.TriageModel = "previous-model"
	if !retiredFleetReport(c) {
		t.Fatal("old model choice was silently ignored")
	}
}
