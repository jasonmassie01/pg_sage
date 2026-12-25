package executor

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

// A review-pilot step runs only under the plan runner's bound evidence check
// and approved query. Any other path that reaches the final preflight with an
// approved pilot item must refuse it.
func TestCheckPlanPreflightRefusesUnboundPilot(t *testing.T) {
	pilot := store.QueuedAction{IdentityKey: PlanStepIdentityPrefix + "1:2",
		ProposedBy: "review-pilot:5", PreconditionHash: "x", Status: "approved"}
	approved := context.WithValue(context.Background(), approvedProposalKey{}, pilot)
	called := 0
	check := func(context.Context) error { called++; return nil }

	unbound := WithReviewTarget(approved, 9)
	if got := reviewTarget(unbound); got != 0 {
		t.Fatalf("target without the plan check: %d", got)
	}
	if err := checkPlanPreflight(unbound, map[string]any{}); err == nil {
		t.Fatal("approved pilot ran without the plan runner's evidence check")
	}
	if err := checkPlanPreflight(WithPlanPreflight(approved, check), map[string]any{}); err == nil {
		t.Fatal("approved pilot ran without its approved query")
	}
	pending := pilot
	pending.Status = "pending"
	held := context.WithValue(context.Background(), approvedProposalKey{}, pending)
	if got := reviewTarget(WithReviewTarget(WithPlanPreflight(held, check), 9)); got != 0 {
		t.Fatalf("target for an unapproved pilot: %d", got)
	}
	if called != 0 {
		t.Fatalf("refused pilots ran the check %d times", called)
	}
	bound := WithReviewTarget(WithPlanPreflight(approved, check), 9)
	if got := reviewTarget(bound); got != 9 {
		t.Fatalf("bound target: %d", got)
	}
	if err := checkPlanPreflight(bound, map[string]any{}); err != nil || called != 1 {
		t.Fatalf("bound pilot: err %v, check called %d times", err, called)
	}
	other := context.WithValue(context.Background(), approvedProposalKey{},
		store.QueuedAction{IdentityKey: "finding:3", Status: "approved"})
	if err := checkPlanPreflight(other, map[string]any{}); err != nil {
		t.Fatalf("non-pilot action refused: %v", err)
	}
}
