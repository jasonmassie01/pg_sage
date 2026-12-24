package api

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Stateless wire projection only. Store lifetime and authorization are exercised
// by TestPlanRoutesDB_StandaloneApproveUpToThenTheStep and its fleet counterpart.
func TestPlanProjectionPreservesLargeIdentifiers(t *testing.T) {
	const last = int64(1<<53 - 1)
	for _, id := range []int64{0, 42, last, last + 1, last + 2, 1<<63 - 1} {
		t.Run(strconv.FormatInt(id, 10), func(t *testing.T) {
			t.Parallel()
			step := changeplan.Step{ID: id}
			if id > 0 {
				step.Runtime.ActionLogID = &id
			}
			source := changeplan.Plan{ID: id, Steps: []changeplan.Step{step, {ID: 23}}}
			raw, err := json.Marshal(projectPlan(source))
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				ID    int64  `json:"id"`
				Text  string `json:"id_text"`
				Steps []struct {
					ID     int64  `json:"id"`
					Text   string `json:"id_text"`
					Action string `json:"action_log_id_text"`
				} `json:"steps"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			want := ""
			if id > last {
				want = strconv.FormatInt(id, 10)
			}
			if doc.ID != id || doc.Text != want || len(doc.Steps) != 2 ||
				doc.Steps[0].ID != id || doc.Steps[0].Text != want ||
				doc.Steps[0].Action != want || doc.Steps[1].Text != "" ||
				doc.Steps[1].Action != "" || doc.Steps[1].ID != 23 {
				t.Fatalf("wrong or rounded link identity %+v, expected %q", doc, want)
			}
		})
	}
}

func TestLargePlanCoverageBindsExactStep(t *testing.T) {
	coverage := []changeplan.StepCoverage{
		{StepID: 9007199254740992, Ordinal: 1},
		{StepID: 9007199254740993, Ordinal: 2},
		{StepID: 13, Ordinal: 3},
	}
	raw, err := json.Marshal(planDetailBody("orders", changeplan.Detail{Coverage: coverage}))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Coverage []struct {
			Text string `json:"step_id_text"`
		} `json:"coverage"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Coverage) != 3 || doc.Coverage[0].Text != "9007199254740992" ||
		doc.Coverage[1].Text != "9007199254740993" || doc.Coverage[2].Text != "" {
		t.Fatalf("approval scope changed: %s", raw)
	}
}
