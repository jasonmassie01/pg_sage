//go:build integration

package coordinator_test

import (
	"errors"
	"testing"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/workload"
)

// Exercise the explicit handoff of a measured, initially advisory review.
// The scheduler path is tested separately in cmd/pg_sage_sidecar.
func TestMeasuredWorkloadThroughReviewApproval(t *testing.T) {
	ctx := t.Context()
	f := workload.New(t)
	seed.Operator(t, f.Pool)
	var id int64
	err := f.Pool.QueryRow(ctx, `INSERT INTO sage.review_run(database_name,kind,rubric_version,
 status,finished_at) VALUES(current_database(),'review','v1','done',now()) RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	view := f.Decision(t)
	if view.Plan != nil || view.RunID != id {
		t.Fatalf("unexpected automatic proposal: %+v", view)
	}
	f.Config.Review.DeepReview.ProposalsEnabled = true
	link, err := bridge.Propose(ctx, f.Pool, f.Database, id, true)
	if err != nil || link == nil || link.Status != "proposed" ||
		link.Revision != view.Discovery.Pilot.Revision || link.ActionID != nil {
		t.Fatalf("missing proposal %+v %v", link, err)
	}
	s := cp.NewStore(f.Pool).WithReviewPilot(true)
	f.ApproveAndMeasure(t, view, link, func(p cp.Plan) {
		if _, err := s.Approve(ctx, p.ID, link.Revision, 7); !errors.Is(err, cp.ErrStaleHash) {
			t.Fatalf("receipt revision did not fail stale approval: %v", err)
		}
		f.AssertIdle(t)
		a, err := s.Approve(ctx, p.ID, p.PlanHash, 7)
		if err != nil || a.PlanHash != link.PlanHash || a.ApproverUserID != 7 {
			t.Fatalf("operator approval %+v %v", a, err)
		}
	})
}
