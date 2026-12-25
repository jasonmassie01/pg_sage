package coordinator_test

import (
	"context"
	"testing"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

// Exercise the coordinator directly and approve through the store. The scheduled
// transport test supplies a different approval callback using the HTTP handler.
func TestPilotThroughHumanApprovalAndMeasurement(t *testing.T) {
	ctx := context.Background()
	c, id := coordinator.PilotDatabase(t)
	if err := c.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	view, err := coordinator.Latest(ctx, c.Pool, c.Database)
	if err != nil || view == nil || view.RunID != id {
		t.Fatalf("scoped pilot decision: %+v %v", view, err)
	}

	pilotfixture.ApproveAndMeasure(t, c.Pool, c.Config, c.Database, view, func(p cp.Plan) {
		approval, err := cp.NewStore(c.Pool).Approve(ctx, p.ID, p.PlanHash, 7)
		if err != nil || approval.PlanHash != p.PlanHash {
			t.Fatalf("approval %+v %v", approval, err)
		}
	})
}
