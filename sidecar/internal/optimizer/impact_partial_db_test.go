package optimizer

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// The estimator's rate helper is a projection. An admitted candidate with
// one observed hour needs the estimate for that hour and no daily verdict.
func TestImpactIntervalPartialBenefit(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	s := decisionSnapshot(t, pool, end, 26*time.Hour, 0, false)
	last := end.Add(-time.Hour)
	changeDecisionRows(t, pool, 23,
		"DELETE FROM sage.query_rollup_hourly WHERE queryid=11 AND hour<$1", last)
	changeDecisionRows(t, pool, 23, `UPDATE sage.query_rollup_coverage
		SET snapshots=0, epoch_source='counters_only', sampled_queryids=0,
		    sampled_exec_ms=0, db_exec_ms=NULL, dealloc_delta=NULL WHERE hour<$1`, last)
	for _, ms := range []int{1000, 1000000, 10000} {
		changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_hourly
			SET calls=100, exec_ms=$1 WHERE queryid=11 AND hour=$2`, ms, last)
		changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_coverage
			SET sampled_exec_ms=$1, db_exec_ms=$1 WHERE hour=$2`, ms, last)
		checkPartialBenefit(t, decisionAdmission(t, pool, s), float64(ms)*.60)
	}
	// The final 10,000 ms is now the only active hour of a known day.
	changeDecisionRows(t, pool, 23, `UPDATE sage.query_rollup_coverage
		SET snapshots=4, epoch_source='recorded', db_exec_ms=0, dealloc_delta=0
		WHERE hour<$1`, last)
	a := decisionAdmission(t, pool, s)
	w := a.Rec.Worth
	if a.Outcome != AdmitRejected || a.Rec.WhatIf != WhatIfRejected || w == nil ||
		w.HoursSeen != 24 || w.SavedMsPerDay != 6000 || !strings.Contains(a.Reason, "60 needed") {
		t.Fatalf("known day should reject 6,000 ms under the 60-second minimum: %+v, %+v", a, w)
	}
}

func checkPartialBenefit(t *testing.T, a Admission, saved float64) {
	t.Helper()
	r, w := a.Rec, a.Rec.Worth
	if a.Outcome != AdmitAccepted || r.Validated || r.WhatIf != WhatIfUnverified ||
		!strings.Contains(r.WhatIfReason, "hour") || strings.Contains(r.WhatIfReason, "needed") ||
		w == nil || w.HoursSeen != 1 || w.WriteMsPerDay >= 0 || w.SizeBytes != 8192 ||
		!slices.Equal(r.AffectedQueryIDs, []int64{11}) || len(w.Beneficiaries) != 1 {
		t.Errorf("partial %g ms must retain the measured plan without significance: %+v", saved, a)
		return
	}
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Observed float64  `json:"observed_saved_ms"`
		Daily    *float64 `json:"saved_ms_per_day"`
		Queries  []struct {
			ID    int64    `json:"queryid"`
			Calls int64    `json:"observed_calls"`
			Saved float64  `json:"observed_saved_ms"`
			Daily *float64 `json:"saved_ms_per_day"`
			Rate  *float64 `json:"calls_per_day"`
		} `json:"beneficiaries"`
	}
	if err := json.Unmarshal(raw, &view); err != nil || len(view.Queries) != 1 {
		t.Fatalf("expected one priced beneficiary: %s, %v", raw, err)
	}
	b := view.Queries[0]
	if view.Observed != saved || view.Daily != nil || b.ID != 11 ||
		b.Calls != 100 || b.Saved != saved || b.Daily != nil || b.Rate != nil ||
		w.Beneficiaries[0].CostBefore != 100 || w.Beneficiaries[0].CostAfter != 40 {
		t.Errorf("want %g ms on 100 observed calls, no unsupported daily rate: %s", saved, raw)
	}
}
