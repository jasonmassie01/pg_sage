//go:build integration

package workload

import (
	"os"
	"testing"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

func TestMain(m *testing.M) {
	os.Exit(testdb.Run(m.Run, "internal/testsupport/pilotfixture/workload"))
}

// A new owner resumes from the same pending plan. A failed authorization
// cannot start a queue item or change the table, even after that restart.
func TestMeasuredPlanSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	f := New(t)
	f.Config.Review.DeepReview.ProposalsEnabled = true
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
	first := f.Decision(t)
	f.Owner = "successor"
	if err = f.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v := f.Decision(t)
	if v.Plan == nil || first.Plan == nil || v.Plan.PlanID != first.Plan.PlanID ||
		v.RunID != first.RunID || v.Plan.PlanHash != first.Plan.PlanHash {
		t.Fatalf("resume replaced the pending proposal: %+v %+v", first.Plan, v.Plan)
	}
	s := cp.NewStore(f.Pool).WithReviewPilot(true)
	f.ApproveAndMeasure(t, v, v.Plan, func(p cp.Plan) {
		if _, err := s.Approve(ctx, p.ID, p.PlanHash, 0); err == nil {
			t.Fatal("accepted approval without an operator")
		}
		f.AssertIdle(t)
		a, err := s.Approve(ctx, p.ID, p.PlanHash, 7)
		if err != nil || a.ApproverUserID != 7 || a.PlanHash != p.PlanHash {
			t.Fatalf("operator approval %+v %v", a, err)
		}
	})
}
