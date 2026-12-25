package main

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
)

// Calls are produced by the two-turn HTTP review in review_submission_test.go.
func checkReviewTrace(t *testing.T, view *coordinator.View) {
	t.Helper()
	for _, s := range view.Stages {
		if s.Name != "model_request_1" {
			continue
		}
		var r modelpass.Trace
		if err := json.Unmarshal(s.Output, &r); err != nil || len(r.Hashes) != 2 ||
			len(r.Hashes[0]) != 64 || r.Hashes[0] == r.Hashes[1] || r.ToolPolicy == "" ||
			r.Model != "local-review" || r.PromptVersion == "" || r.PackHash == "" ||
			r.MaxTokens <= 0 || r.MaxSteps <= 0 || r.MaxCalls <= 0 || r.Status != "done" {
			t.Fatalf("missing review model provenance %+v %v", r, err)
		}
		return
	}
	t.Fatal("missing scheduled model request receipt")
}
