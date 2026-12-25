package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// A read projection cannot change execution authority or the plan hash.
// Store and grant enforcement are exercised by the route integration tests.
func TestPlanExecutionRisk(t *testing.T) {
	const hash = "unchanged"
	plan := changeplan.Plan{PlanHash: hash, Steps: []changeplan.Step{
		{Kind: changeplan.KindAction, ActionType: "analyze_table",
			ProposedSQL: "ANALYZE public.orders"},
		{Kind: changeplan.KindAction, ActionType: "create_index_concurrently",
			ProposedSQL: "CREATE INDEX CONCURRENTLY idx ON public.orders (id)"},
		{Kind: changeplan.KindAction, ActionType: "analyze_table",
			ProposedSQL: "SELECT pg_terminate_backend(4242)"},
		{Kind: changeplan.KindAction, ActionType: "unknown"},
		{Kind: changeplan.KindOperator}, {Kind: changeplan.KindCheck},
	}}
	wire, err := json.Marshal(planDetailBody("orders", changeplan.Detail{Plan: plan}))
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Plan struct {
			Steps []struct {
				Risk *string `json:"action_risk"`
			} `json:"steps"`
		} `json:"plan"`
		Hash string `json:"plan_hash"`
	}
	if err := json.Unmarshal(wire, &body); err != nil {
		t.Fatal(err)
	}
	if body.Hash != hash || len(body.Plan.Steps) != len(plan.Steps) {
		t.Fatalf("projection changed identity: %+v", body)
	}
	for i, want := range []string{"safe", "moderate", "high", "high", "", ""} {
		got := body.Plan.Steps[i].Risk
		if want == "" && got != nil || want != "" && (got == nil || *got != want) {
			t.Errorf("wrong execution risk for stage %d, want %q: %s", i+1, want, wire)
		}
	}
}

func TestStageIdentityReadProjection(t *testing.T) {
	p := changeplan.Plan{Steps: []changeplan.Step{
		{Ordinal: 1, Kind: changeplan.KindAction, ActionType: "analyze_table",
			ProposedSQL: "SELECT pg_terminate_backend(4242)"},
		{Ordinal: 2, Kind: changeplan.KindAction, ActionType: "analyze_table",
			ProposedSQL: "ANALYZE public.t"},
		{Ordinal: 3, Kind: changeplan.KindOperator},
		{Ordinal: 4, Kind: changeplan.KindAction, ActionType: "unknown"},
	}}
	raw, err := json.Marshal(projectPlan(p))
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Steps []struct {
			Conflict *string `json:"action_issue"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || len(reply.Steps) != 4 {
		t.Fatalf("unreadable steps: %s (%v)", raw, err)
	}
	for i, r := range reply.Steps {
		if i == 0 || i == 3 {
			if r.Conflict == nil || *r.Conflict == "" || strings.Contains(*r.Conflict, "4242") {
				t.Errorf("stage %d lacks a safe conflict reason: %s", i+1, raw)
			}
		} else if r.Conflict != nil {
			t.Errorf("false positive on stage %d: %s", i+1, *r.Conflict)
		}
	}
}
