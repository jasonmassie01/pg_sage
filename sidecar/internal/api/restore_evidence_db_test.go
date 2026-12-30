package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/backup"
	"github.com/pg-sage/sidecar/internal/drill"
	"github.com/pg-sage/sidecar/internal/mcp"
)

// The scheduler runs serially per database. TestRestoreDrillRoutesDB_ConcurrentRequests...
// checks concurrent observation. Here the write failed but the finding was saved.
func TestRestoreEvidenceUnrecorded(t *testing.T) {
	mgr, mux, reads := drillFleet(t, "rds_restore")
	ctx := t.Context()
	inst := mgr.GetInstance("orders")
	failure := drill.Result{Database: "orders", RequestedAt: drillNow,
		Failure: "Could not record the restore result."}
	if err := drill.ReportResult(ctx, inst.Pool, nil, failure); err != nil {
		t.Fatal(err)
	}
	code, body := drillGet(t, mux, "/api/v1/databases/orders/restore-drills")
	view := decodeDrillHistory(t, body)
	if code != http.StatusOK || view.Status != drill.RecoverFailed ||
		!strings.Contains(view.Reason, "restore") || view.LastPass == nil ||
		!view.LastPass.Passed || len(view.Drills) != 2 {
		t.Errorf("restore history status %d %q, reason %q", code, view.Status, view.Reason)
	}
	card := reads.backupView(ctx, cardRegistration{inst: inst}, backup.Answer{}, false, drillNow)
	if card.Issue != "test_restore_failed" {
		t.Errorf("backup report = %q %q", card.Issue, card.Text)
	}
	fleet := fleetRecoverability(ctx, mgr, []string{"orders", "ledger"}, reads)
	if fleet.Total != 2 || fleet.Failed != 1 || fleet.Passed != 1 {
		t.Errorf("fleet counted %d failures and %d passes", fleet.Failed, fleet.Passed)
	}
	bot := restoreDrillsMCP{mgr: mgr, reads: reads}
	result, err := bot.RestoreDrills(ctx, mcp.RestoreDrillsRequest{Database: "orders"})
	got, ok := result.(drill.FleetRecoverability)
	if err != nil || !ok || got.Total != 1 || got.Failed != 1 || got.Passed != 0 {
		t.Errorf("agent status %+v, err=%v", got, err)
	}
}

func TestRestoreEvidenceRepaired(t *testing.T) {
	mgr, mux, reads := drillFleet(t, "rds_restore")
	ctx := t.Context()
	inst := mgr.GetInstance("orders")
	if err := drill.ReportResult(ctx, inst.Pool, nil, drillFail("orders", drillNow)); err != nil {
		t.Fatal(err)
	}
	success := drillPass("orders", drillNow, 660)
	success.Invariants = append(success.Invariants, drill.Invariant{
		Name: "backup_age", Status: drill.StatusPass, Evidence: "within the limit",
	})
	id, err := reads.store(inst).Record(ctx, success)
	if err != nil || id == 0 {
		t.Fatalf("new drill id %d, err=%v", id, err)
	}
	success.ID = id
	if err := drill.ReportResult(ctx, inst.Pool, nil, success); err != nil {
		t.Fatal(err)
	}
	code, body := drillGet(t, mux, "/api/v1/databases/orders/restore-drills")
	view := decodeDrillHistory(t, body)
	if code != http.StatusOK || view.Status != drill.RecoverPassed ||
		view.Latest == nil || view.LastPass == nil || view.Latest.ID != id ||
		view.LastPass.ID != id || !strings.Contains(view.Latest.RecoverySummary, "8 min") ||
		view.Latest.RecoverySummary != view.LastPass.RecoverySummary {
		t.Fatalf("wrong repaired result, status %d %q, latest %+v", code, view.Status, view.Latest)
	}
}

func TestRestoreEvidenceFirstFailure(t *testing.T) {
	mgr, _, reads := drillFleet(t, "rds_restore")
	inst := mgr.GetInstance("reports")
	ctx := t.Context()
	if err := drill.ReportResult(ctx, inst.Pool, nil, drillFail("reports", drillNow)); err != nil {
		t.Fatal(err)
	}
	history, rec, err := reads.read(ctx, inst, 1, drillNow.Add(time.Hour))
	if err != nil || rec.Status != drill.RecoverFailed || len(history) != 0 ||
		rec.LastPass != nil || rec.Latest != nil || rec.Reason == "" {
		t.Fatalf("first failure became %+v, records %d, error %v", rec, len(history), err)
	}
}
