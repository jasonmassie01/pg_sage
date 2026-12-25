package executor

import (
	"context"
	"encoding/json"
	"testing"
)

// The marker is scoped to this context, with no process-wide state.
func TestPlanProposalMarker(t *testing.T) {
	ctx := context.Background()
	good := json.RawMessage(`{"plan_id":5,"step_id":14,"plan_hash":"hash"}`)
	if err := requirePlanProposal(ctx, 12, good); err == nil {
		t.Fatal("unguarded proposal")
	}
	marked := WithPlanProposal(ctx, 12, 5, 14, "hash")
	if err := requirePlanProposal(marked, 12, good); err != nil {
		t.Fatalf("matching proposal: %v", err)
	}
	for _, bad := range []json.RawMessage{nil, {}, json.RawMessage("null"),
		json.RawMessage(`{"plan_id":5,"step_id":15,"plan_hash":"hash"}`),
		json.RawMessage(`{"plan_id":5,"step_id":14,"plan_hash":"other"}`)} {
		if err := requirePlanProposal(marked, 12, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if err := requirePlanProposal(marked, 13, good); err == nil {
		t.Fatal("wrong finding")
	}
}
