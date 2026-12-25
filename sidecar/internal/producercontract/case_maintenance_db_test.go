//go:build integration

package producercontract

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/signalid"
	"github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

// Distinct new databases keep the previous vacuum counter from masking a wrong target.
func TestProjectedMaintenanceTouchesOnlyTheNamedTable(t *testing.T) {
	f := cases.SourceFinding{ID: "1", Category: "table_bloat", ObjectType: "table",
		ObjectIdentifier: "public.other", Title: "Dead rows", ObservedAt: time.Now()}
	i := cases.SourceIncident{ID: "2", SignalIDs: []string{signalid.VacuumBlocked},
		AffectedObjects: []string{"public.other"}, Source: "deterministic",
		RootCause:      "Autovacuum falling behind -- dead tuple accumulation",
		LastDetectedAt: time.Now(), Confidence: .86}
	for source, c := range map[string]cases.Case{
		"finding": cases.ProjectFinding(f, executor.ClassifySQL), "incident": cases.ProjectIncident(i),
	} {
		t.Run(source, func(t *testing.T) {
			db, _ := plant(t)
			count := 0
			for _, a := range c.ActionCandidates {
				if a.ActionType != "vacuum_table" {
					continue
				}
				producerproof.Check(t, a.ActionType, a.ProposedSQL, "")
				if _, err := db.Exec(t.Context(), a.ProposedSQL); err != nil {
					t.Fatal(err)
				}
				count++
			}
			if count != 1 {
				t.Fatalf("want one vacuum: %+v", c.ActionCandidates)
			}
			for deadline := time.Now().Add(7 * time.Second); time.Now().Before(deadline); {
				var ok bool
				err := db.QueryRow(t.Context(), `SELECT vacuum_count=1 AND last_vacuum IS NOT NULL
     AND (SELECT count(*) FROM public.other)=12000
     AND (SELECT vacuum_count FROM pg_stat_user_tables WHERE relid='public.parent'::regclass)=0
     FROM pg_stat_user_tables WHERE relid='public.other'::regclass`).Scan(&ok)
				if err != nil {
					t.Fatal(err)
				}
				if ok {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			t.Fatal("missing vacuum receipt or wrong target")
		})
	}
}
