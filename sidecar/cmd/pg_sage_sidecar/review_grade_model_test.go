package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Read the scheduled review twice, through authenticated HTTP and the MCP backend.
// The second review must never display the first one's provider.
func TestScheduledModelPassOnBothGradeReaders(t *testing.T) {
	rt := boundaryRuntime(t, "model_report")
	hits := attachReviewProvider(t, rt)
	steadyHours(t, rt)
	first := scheduleBoundary(t, rt, 17)
	requireDiscovery(t, rt, first)
	checkScheduledModelPass(t, rt, first, report.PassDone, "local-review")
	rt.cfg.Review.ModelPass = config.ReviewModelPassOff
	next := scheduleBoundary(t, rt, 18)
	requireDeterministic(t, next, report.PassSkipped)
	checkScheduledModelPass(t, rt, next, report.PassSkipped, "")
	if first.RunID == next.RunID || hits.Load() != 2 {
		t.Fatalf("runs %d/%d, provider requests %d", first.RunID, next.RunID, hits.Load())
	}
	noReviewEffect(t, rt)
}

func checkScheduledModelPass(t *testing.T, rt *databaseRuntime, v *coordinator.View,
	status report.PassStatus, model string) {
	t.Helper()
	want := requireReviewStage(t, v, "model", string(status))
	db := rt.spec.Name
	a := scheduledAdmin(t, rt)
	path := "/api/v1/databases/" + url.PathEscape(db) + "/review/grade"
	w := adminAPIRequest(t, a.router, rt.spec.Pool, a.user, http.MethodGet, path, struct{}{})
	if w.Code != http.StatusOK {
		t.Fatalf("read grade for %d: HTTP %d", v.RunID, w.Code)
	}
	mgr := fleet.NewManager(rt.cfg)
	mgr.RegisterInstance(&fleet.DatabaseInstance{
		Name: db, Pool: rt.spec.Pool, Status: &fleet.InstanceStatus{Connected: true},
	})
	value, err := api.ReviewGradeMCP(mgr).ReviewGrade(rt.ctx, mcp.ReviewGradeRequest{Database: db})
	if err != nil {
		t.Fatalf("read MCP grade for %d: %v", v.RunID, err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	for source, body := range map[string][]byte{"HTTP": w.Body.Bytes(), "MCP": raw} {
		var got struct {
			Latest        rubric.Run       `json:"latest"`
			Investigation coordinator.View `json:"investigation"`
			Report        report.RunReport `json:"report"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("%s grade: %v", source, err)
		}
		pass := got.Report.ModelPass
		if got.Latest.ID != v.RunID || got.Investigation.RunID != v.RunID ||
			got.Report.RunID != v.RunID || pass.Status != status || pass.Model != model ||
			pass.Reason != want.Reason || (status == report.PassSkipped && pass.Reason == "") {
			t.Fatalf("%s report %d: %+v, want %s %q %q for review %d", source,
				got.Report.RunID, pass, status, model, want.Reason, v.RunID)
		}
	}
}
