package api

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/drill"
)

// The scheduler delivers one result per database at a time. Parallel readers are
// exercised by the concurrent route test. Use a real source finding and store.
func TestRestoreEvidenceForecastAfterGap(t *testing.T) {
	mgr, _, reads := drillFleet(t, "rds_restore")
	ctx := t.Context()
	inst := mgr.GetInstance("reports")
	now := time.Now().UTC().Truncate(time.Second)
	for i := -5; i <= 5; i++ {
		at := now.Add(time.Duration(i) * time.Hour)
		row := drillPass(inst.Name, at, 600)
		row.Provider = clone.CommandAdapter
		row.Invariants = append(row.Invariants,
			drill.Invariant{Name: "backup_age", Status: drill.StatusPass},
			drill.Invariant{Name: "database", Status: drill.StatusPass})
		if i == 0 {
			row = drillFail(inst.Name, at)
			row.Failure = "Could not save restore history"
		} else {
			id, err := reads.store(inst).Record(ctx, row)
			if err != nil || id <= 0 {
				t.Fatalf("history result %d, err=%v", id, err)
			}
			row.ID = id
		}
		if err := drill.ReportResult(ctx, inst.Pool, nil, row); err != nil {
			t.Fatal(err)
		}
		_, rec, err := reads.read(ctx, inst, 1, at)
		want := drill.RecoverPassed
		if i == 0 {
			want = drill.RecoverFailed
		}
		predicted := i == -1 || i == 5
		if err != nil || rec.Status != want || (rec.NextRestore != nil) != predicted ||
			rec.NextRestore != nil && rec.NextRestore.Seconds != 600 {
			t.Errorf("trial %d status %q, forecast=%v want %v, err=%v",
				i, rec.Status, rec.NextRestore != nil, predicted, err)
		}
	}
}

func TestRestoreEvidenceFirstCommand(t *testing.T) {
	mgr, _, reads := drillFleet(t, "none")
	inst := mgr.GetInstance("reports")
	reads.cfg.Drill.Command.RestoreArgv = []string{"/test/restore"}
	reads.cfg.Drill.Command.DestroyArgv = []string{"/test/cleanup"}
	rows, rec, err := reads.read(t.Context(), inst, 1, drillNow)
	if err != nil || len(rows) != 0 || rec.Status != drill.RecoverNeverDrilled ||
		rec.NextRestore != nil || rec.LastPass != nil || rec.Advice != "" {
		t.Errorf("before first command got %q with %q, err=%v", rec.Status, rec.Advice, err)
	}
}
