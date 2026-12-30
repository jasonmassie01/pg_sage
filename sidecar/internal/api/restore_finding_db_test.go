package api

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/drill"
)

// The control store missed a result. Only the member's alert survived.
// A database's display name or a provider's message is not a workload query.
func TestRestoreEvidenceSystemFinding(t *testing.T) {
	for _, trial := range []struct{ name, reason string }{
		{"pg_sage_orders", "Could not save the latest drill."},
		{"orders", "Could not save the latest pg_sage drill."},
	} {
		t.Run(trial.name, func(t *testing.T) {
			mgr, _, reads := drillFleet(t, "rds_restore")
			inst := mgr.GetInstance("orders")
			inst.Name = trial.name
			ctx := t.Context()
			var sent drillPages
			failure := drillFail(inst.Name, drillNow)
			failure.Failure = trial.reason
			if err := drill.ReportResult(ctx, inst.Pool, &sent, failure); err != nil {
				t.Fatal(err)
			}
			_, rec, err := reads.read(ctx, inst, 1, drillNow)
			if err != nil || sent != 1 || rec.Status != drill.RecoverFailed ||
				rec.NextRestore != nil || rec.Reason == "" {
				t.Errorf("missing failure: %d pages, %s %q, err %v", sent, rec.Status, rec.Reason, err)
			}
			if trial.name == "orders" && rec.LastPass == nil {
				t.Error("the preceding pass must remain visible as history")
			}
		})
	}
}

// Check two live views of the same member, including a late success on its
// replacement. A successful restore in one registration cannot clear the other.
func TestRestoreEvidenceFindingRegistration(t *testing.T) {
	mgr, _, reads := drillFleet(t, "rds_restore")
	inst := mgr.GetInstance("reports")
	ctx := t.Context()
	var sent drillPages
	report := func(id int, pass bool) {
		t.Helper()
		row := drillFail(inst.Name, drillNow)
		row.DatabaseID, row.Passed = id, pass
		if err := drill.ReportResult(ctx, inst.Pool, &sent, row); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id int, status string) {
		t.Helper()
		inst.DatabaseID = id
		history, rec, err := reads.read(ctx, inst, 1, drillNow)
		if err != nil || len(history) != 0 || rec.Status != status || rec.NextRestore != nil {
			t.Errorf("ID %d: got %d rows, %s, err %v, want %s", id, len(history),
				rec.Status, err, status)
		}
	}
	report(71, false)
	check(71, drill.RecoverFailed)
	check(72, drill.RecoverNeverDrilled)
	check(0, drill.RecoverNeverDrilled)
	report(72, true)
	check(71, drill.RecoverFailed)
	report(72, false)
	report(71, true)
	check(72, drill.RecoverFailed)
	check(71, drill.RecoverNeverDrilled)
	if sent != 3 {
		t.Errorf("two failures and one resolution should send three pages, got %d", sent)
	}
}

func TestRestoreEvidenceMutedSystemRetry(t *testing.T) {
	mgr, _, reads := drillFleet(t, "rds_restore")
	inst := mgr.GetInstance("orders")
	ctx := t.Context()
	var sent drillPages
	report := func(result drill.Result) {
		t.Helper()
		if err := drill.ReportResult(ctx, inst.Pool, &sent, result); err != nil {
			t.Fatal(err)
		}
	}
	failure := drillFail(inst.Name, drillNow)
	report(failure)
	id := muteRestore(t, inst.Pool, false)
	report(drillPass(inst.Name, drillNow, 660))
	failure.Failure = "No pg_sage restore history could be saved."
	report(failure)
	_, rec, err := reads.read(ctx, inst, 1, drillNow)
	if err != nil || rec.Status != drill.RecoverFailed || sent != 1 {
		t.Errorf("muted retry: status %s, pages %d, err %v", rec.Status, sent, err)
	}
	verifyMutedRetry(t, inst.Pool, id, failure.Failure)
}
