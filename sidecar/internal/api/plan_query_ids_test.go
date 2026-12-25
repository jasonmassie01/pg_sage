package api

import (
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"testing"
)

// HTTP clients using IEEE-754 doubles need exact identifiers alongside
// the unchanged numeric contract for int64 clients. Rendering is stateless.
func TestPlanDetail_ExactQueryIDsInScopeAndStages(t *testing.T) {
	f := newPlanFixture(t, "orders")
	ids := []int64{101, math.MinInt64, -9223372036854775807, math.MaxInt64, 9007199254740992}
	f.fake.detail.Plan.Scope.QueryIDs = ids
	f.fake.detail.Plan.Steps[0].TargetQueryIDs = ids
	h := f.router(testViewerUser(), false)
	for _, path := range []string{"/api/v1/plans/7", "/api/v1/plans"} {
		code, _, body := planCall(t, h, http.MethodGet, path, "", "")
		type payload struct {
			Scope struct {
				IDs  []int64  `json:"queryids"`
				Text []string `json:"queryids_text"`
			} `json:"scope"`
			Steps []struct {
				IDs  []int64  `json:"target_queryids"`
				Text []string `json:"target_queryids_text"`
			} `json:"steps"`
		}
		var out struct {
			Plan  payload
			Plans []payload
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || code != 200 {
			t.Fatalf("read %s: %d %v", path, code, err)
		}
		p := out.Plan
		if len(out.Plans) > 0 {
			p = out.Plans[0]
		}
		want := []string{"101", "-9223372036854775808", "-9223372036854775807",
			"9223372036854775807", "9007199254740992"}
		if !slices.Equal(p.Scope.IDs, ids) || !slices.Equal(p.Scope.Text, want) {
			t.Fatalf("scope in %s: %+v", path, p.Scope)
		}
		if path == "/api/v1/plans/7" && (len(p.Steps) != 3 || !slices.Equal(p.Steps[0].IDs, ids) ||
			!slices.Equal(p.Steps[0].Text, want) || p.Steps[1].Text != nil) {
			t.Fatalf("target query IDs: %+v", p.Steps)
		}
	}
}
