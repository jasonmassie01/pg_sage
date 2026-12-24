package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/review/handoff"
)

// Parallel cancellation, invalid IDs and missing databases are exercised by
// TestInvestigationControlRequiresAdminAndCurrentState in this same live fixture.
func TestReviewHandoffSharedByPinnedRecordGradeAndMCP(t *testing.T) {
	p := auditPool(t, "review_handoff")
	id := seedInvestigation(t, p)
	mux := reviewMux(t, p)
	base := "/api/v1/databases/orders/review/"
	code, raw := drillGet(t, mux, fmt.Sprintf("%sruns/%d", base, id))
	var record struct {
		Brief handoff.Brief `json:"handoff"`
	}
	if code != 200 || json.Unmarshal(raw, &record) != nil {
		t.Fatal("missing record", code)
	}
	b := record.Brief
	if b.Owner != "pg_sage" || b.RunID != strconv.FormatInt(id, 10) || b.Database != "orders" ||
		b.Task != "observe" || b.CheckAt == nil || b.Change != "held" || b.Comparison != nil {
		t.Fatalf("wrong control %+v", b)
	}
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: p,
		Config: config.DatabaseConfig{Name: "orders"}, Status: &fleet.InstanceStatus{Connected: true}})
	req := mcp.ReviewGradeRequest{Database: "orders"}
	result, err := ReviewGradeMCP(mgr).ReviewGrade(t.Context(), req)
	data, encErr := json.Marshal(result)
	gradeCode, grade := drillGet(t, mux, base+"grade")
	if err != nil || encErr != nil || gradeCode != 200 {
		t.Fatal(err, encErr, gradeCode)
	}
	for _, body := range [][]byte{grade, data} {
		var report struct {
			Investigation struct {
				Brief handoff.Brief `json:"handoff"`
			} `json:"investigation"`
		}
		if json.Unmarshal(body, &report) != nil || !reflect.DeepEqual(b, report.Investigation.Brief) {
			t.Errorf("handoff mismatch %+v", report)
		}
	}
	checkInvestigation(t, p, id, "waiting_observation", "waiting", false)
}
