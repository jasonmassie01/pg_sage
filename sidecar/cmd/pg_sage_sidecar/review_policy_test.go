package main

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// Pure policy projection. Bridge lifecycle tests cover concurrent admission,
// late changes, real approvals, execution, invalidation and refusal.
func TestStoppingReadsDoesNotRevokeApprovedWork(t *testing.T) {
	rt := &databaseRuntime{}
	if rt.reviewPilotEnabled() || rt.reviewDispatchEnabled() {
		t.Fatal("empty config authorized a review change")
	}
	rt.cfg = config.DefaultConfig()
	cfg := &rt.cfg.Review
	cfg.Enabled = true
	cfg.DeepReview.Enabled = true
	if rt.reviewPilotEnabled() || rt.reviewDispatchEnabled() {
		t.Fatal("default pilot authorized a review change")
	}
	cfg.DeepReview.ProposalsEnabled = true
	if !rt.reviewPilotEnabled() || !rt.reviewDispatchEnabled() {
		t.Fatal("enabled pilot cannot enter approval")
	}
	cfg.DeepReview.Enabled = false
	if rt.reviewPilotEnabled() || !rt.reviewDispatchEnabled() {
		t.Fatal("stopping investigations must preserve previously approved work only")
	}
	cfg.Enabled = false
	if rt.reviewPilotEnabled() || !rt.reviewDispatchEnabled() {
		t.Fatal("stopping grading changed approved dispatch")
	}
	cfg.DeepReview.ProposalsEnabled = false
	if rt.reviewDispatchEnabled() {
		t.Fatal("revoked pilot can dispatch new effects")
	}
}
