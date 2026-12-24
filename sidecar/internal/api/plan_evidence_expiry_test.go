package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// The plan page shows when a review plan's approval closes:
// plan.evidence_expires_at, absent for a plan without review evidence.
func TestPlanDetailBodyCarriesEvidenceExpiry(t *testing.T) {
	expires := time.Date(2026, 12, 18, 11, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		expires *time.Time
		want    any
	}{
		{"review plan", &expires, "2026-12-18T11:30:00Z"},
		{"operator plan", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := changeplan.Detail{Plan: changeplan.Plan{ID: 7, PlanHash: goldenHash},
				EvidenceExpiresAt: tc.expires}
			raw, err := json.Marshal(planDetailBody("orders", d))
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Plan map[string]any `json:"plan"`
			}
			if err = json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			got, present := body.Plan["evidence_expires_at"]
			if got != tc.want || present != (tc.want != nil) || body.Plan["id"] != 7.0 {
				t.Fatalf("plan.evidence_expires_at %v (present %v), want %v: %s",
					got, present, tc.want, raw)
			}
		})
	}
}
