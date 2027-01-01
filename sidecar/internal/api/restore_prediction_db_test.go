package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/drill"
)

// Use a sequential history. Simultaneous readers are exercised by the route's
// concurrent request test. The 1-row page should give the same forecast as the full page.
func TestRestoreEvidencePrediction(t *testing.T) {
	mgr, mux, reads := drillFleet(t, "rds_restore")
	inst := mgr.GetInstance("reports")
	ctx := t.Context()
	store := reads.store(inst)
	for i, duration := range []float64{661, 665, 650, 660, 640} {
		at := drillNow.AddDate(0, 0, i-5)
		row := drillPass(inst.Name, at, duration)
		row.Provider = clone.CommandAdapter
		row.Invariants = append(row.Invariants,
			drill.Invariant{Name: "backup_age", Status: drill.StatusPass},
			drill.Invariant{Name: "database", Status: drill.StatusPass})
		if id, err := store.Record(ctx, row); err != nil || id <= 0 {
			t.Fatalf("drill %d returned %d, %v", i, id, err)
		}
		if i < 4 {
			checkEstimate(t, mux, 1, false)
		}
	}
	checkEstimate(t, mux, 1, true)
	checkEstimate(t, mux, 20, true)
	if err := drill.ReportResult(ctx, inst.Pool, nil,
		drillFail(inst.Name, drillNow.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	checkEstimate(t, mux, 20, false)
}

func checkEstimate(t *testing.T, mux http.Handler, limit int, want bool) {
	t.Helper()
	path := "/api/v1/databases/reports/restore-drills?limit=" + strconv.Itoa(limit)
	code, body := drillGet(t, mux, path)
	var report struct {
		Estimate *struct {
			Seconds float64 `json:"seconds"`
			Samples int     `json:"samples"`
			Text    string  `json:"explanation"`
		} `json:"next_restore"`
		Drills []drill.Result `json:"drills"`
	}
	if err := json.Unmarshal(body, &report); err != nil || code != http.StatusOK ||
		len(report.Drills) == 0 || len(report.Drills) > limit {
		t.Fatalf("bad history status %d, length %d, err=%v", code, len(report.Drills), err)
	}
	got := report.Estimate
	if (got != nil) != want {
		t.Errorf("estimate present=%v, want %v, limit %d", got != nil, want, limit)
	}
	if got != nil && (got.Seconds != 660 || got.Samples != 5 ||
		!strings.Contains(got.Text, "11 min") || !strings.Contains(got.Text, "restore")) {
		t.Errorf("estimate %+v, want 11 minute restore from 5 observations", got)
	}
}
