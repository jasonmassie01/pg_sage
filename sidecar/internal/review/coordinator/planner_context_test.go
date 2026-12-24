package coordinator

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

const measuredStudy = `{"what_if_verdict":"verified","hypopg_validated":true,
 "estimated_size_bytes":9007199254740993,"estimated_improvement_pct":37.25,
 "what_if_measured":6,"what_if_unplanned_queryids":[],
 "what_if_reason":"PRIVATE","llm_rationale":"PRIVATE"}`

func applyStudy(t *testing.T, c *Coordinator, patch string) {
	t.Helper()
	tag, err := c.Pool.Exec(t.Context(), `UPDATE sage.findings
 SET detail=detail||$1::jsonb WHERE category='missing_index'`, patch)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("patching study", tag, err)
	}
}

// Real typed optimizer findings. Concurrent takeovers and separate approval
// are exercised in TestLockRecheckAfterHandoffNeedsFreshEvidenceAndHumanApproval.
func TestPlannerAssessmentSurvivesReviewWithoutLeakingEvidence(t *testing.T) {
	c, id := pilotDatabase(t)
	c.Config.Review.DeepReview.ProposalsEnabled = true
	applyStudy(t, c, measuredStudy)
	if err := c.Run(t.Context(), rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "concluded")
	d, err := json.Marshal(v.Discovery)
	var saved struct {
		Plan struct {
			State    string  `json:"state"`
			Size     string  `json:"size_bytes"`
			Revision string  `json:"revision"`
			Pct      float64 `json:"cost_reduction_pct"`
			Planned  int     `json:"planned"`
		} `json:"planner"`
	}
	x := &saved.Plan
	if err != nil || json.Unmarshal(d, &saved) != nil || v.Plan == nil ||
		x.State != "verified" || x.Pct != 37.25 || x.Size != "9007199254740993" ||
		x.Planned != 6 || x.Revision != v.Plan.Revision || x.Revision == "" ||
		strings.Contains(string(d), "PRIVATE") {
		t.Fatalf("planner receipt %+v %v", x, err)
	}
	assertNoEffect(t, c, 0, 1)
}

func TestPlannerRefusesContradictionsEvenDuringRecheck(t *testing.T) {
	c, id, release := blockedPilot(t, true, 0)
	release()
	lockDue(t, c, id)
	applyStudy(t, c, `{"what_if_verdict":"rejected","what_if_reason":"PRIVATE"}`)
	if err := c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "inconclusive")
	if v.Plan != nil || v.NextWake != nil {
		t.Fatal("rejected finding reached approval")
	}
	assertNoEffect(t, c, 1, 0)
}

func TestPlannerRefusalAndLegacyApprovalBoundaries(t *testing.T) {
	e := measuredEpisode(t)
	seed.Findings(t, e.Pool)
	p, err := e.inspectPilot(t.Context())
	if err != nil || p.Proposal == nil || p.Revision == "" {
		t.Fatalf("unverified optimizer finding %+v %v", p, err)
	}
	applyStudy(t, e.Coordinator, measuredStudy)
	fresh, err := e.inspectPilot(t.Context())
	if err != nil || fresh.Proposal == nil || fresh.Revision != p.Revision {
		t.Fatal("descriptive context changed the bound operation", err)
	}
	for _, patch := range []string{
		`{"what_if_verdict":"rejected"}`,
		`{"hypopg_validated":false}`,
		`{"what_if_unplanned_queryids":[3]}`,
		`{"what_if_measured":-1}`,
		`{"estimated_improvement_pct":101}`,
		`{"estimated_size_bytes":"wrong"}`,
		`{"what_if_verdict":"private"}`,
	} {
		applyStudy(t, e.Coordinator, measuredStudy)
		applyStudy(t, e.Coordinator, patch)
		x, err := e.inspectPilot(t.Context())
		if err != nil || x.Status != "observe" || x.Proposal != nil || x.Revision == p.Revision ||
			!strings.Contains(strings.ToLower(x.Decision), "planner") || x.BlockedByLock() {
			t.Errorf("ineligible %s status %s %s %v", patch, x.Status, x.Decision, err)
		}
	}
}

func TestPlannerNewRefusalBlocksAlreadyIssuedProposal(t *testing.T) {
	c, id := pilotDatabase(t)
	c.Config.Review.DeepReview.ProposalsEnabled = true
	seed.Operator(t, c.Pool)
	applyStudy(t, c, measuredStudy)
	if err := c.Run(t.Context(), rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "concluded")
	if v.Plan == nil || v.Plan.PlanID == 0 || v.Plan.PlanHash == "" {
		t.Fatal("no pending approval to challenge")
	}
	s := cp.NewStore(c.Pool).WithReviewPilot(true)
	applyStudy(t, c, `{"what_if_verdict":"rejected","what_if_reason":"PRIVATE"}`)
	a, err := s.Approve(t.Context(), v.Plan.PlanID, v.Plan.PlanHash, 7)
	if !errors.Is(err, cp.ErrNotApprovable) || a.PlanHash != "" ||
		!strings.Contains(err.Error(), "planner") || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("unexpected refusal", err)
	}
	assertNoEffect(t, c, 0, 1)
}
