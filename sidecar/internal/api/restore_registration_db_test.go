package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/clone"
	"github.com/pg-sage/sidecar/internal/drill"
)

// Each read uses a new manager over the same control store. The registrations
// never coexist in a manager. Only persisted evidence crosses this boundary.
func TestRestoreEvidenceRegistrationDB_ReusedName(t *testing.T) {
	const old, fresh = 71, 72
	seed, _, _ := drillFleet(t, clone.CommandAdapter)
	member := seed.GetInstance("reports").Pool
	control := auditPool(t, "restore_registration")
	store := drill.NewStore(control)
	record := func(id int, row drill.Result) *drill.Result {
		t.Helper()
		row.DatabaseID, row.Provider = id, clone.CommandAdapter
		var err error
		row.ID, err = store.Record(context.Background(), row)
		if err != nil || row.ID <= 0 {
			t.Fatalf("record registration %d: row %d, error %v", id, row.ID, err)
		}
		return &row
	}
	check := func(name string, id int, want *drill.Result) {
		t.Run(name, func(t *testing.T) {
			checkRegistrationRead(t, member, control, id, want)
		})
	}
	ago := func(hours int) time.Time { return drillNow.Add(-time.Duration(hours) * time.Hour) }
	legacy := record(0, drillPass("reports", ago(15), 660))
	check("legacy row remains readable", 0, legacy)
	check("positive ID cannot claim a legacy pass", old, nil)
	for h := 14; h >= 10; h-- {
		record(old, drillPass("reports", ago(h), 900))
	}
	check("five prior passes cannot establish recovery or timing", fresh, nil)
	record(old, drillFail("reports", ago(9)))
	check("prior failure cannot establish failure", fresh, nil)
	own := record(fresh, drillPass("reports", ago(8), 720))
	check("replacement has its own pass", fresh, own)
	for h := 7; h >= 3; h-- {
		record(old, drillPass("reports", ago(h), 960))
	}
	check("filter before taking newest pass and estimating time", fresh, own)
	record(old, drillFail("reports", ago(2)))
	check("late failure cannot displace the replacement pass", fresh, own)
	check("legacy reader cannot claim registered rows", 0, legacy)
}

func checkRegistrationRead(t *testing.T, member, control *pgxpool.Pool, id int,
	want *drill.Result) {
	t.Helper()
	results := func(string) *pgxpool.Pool { return control }
	mgr, mux, reads := drillFleetOn(t, member, clone.CommandAdapter, results)
	inst := mgr.GetInstance("reports")
	inst.DatabaseID = id
	status, cost := drill.RecoverNeverDrilled, ""
	rows := []drill.Result{}
	if want != nil {
		status, cost, rows = drill.RecoverPassed, want.CostLabel, []drill.Result{*want}
	}
	got, rec, err := reads.read(context.Background(), inst, 1, drillNow)
	if err != nil || !reflect.DeepEqual(got, rows) {
		t.Errorf("registration %d limit 1 = %+v, %v, want %+v", id, got, err, rows)
	}
	checkRegistrationStatus(t, "read", rec, status, want)
	code, body := drillGet(t, mux, "/api/v1/databases/reports/restore-drills")
	page := decodeDrillHistory(t, body)
	if code != http.StatusOK || page.Database != "reports" || page.Status != status ||
		!reflect.DeepEqual(page.Drills, rows) || !reflect.DeepEqual(page.Latest, want) ||
		!reflect.DeepEqual(page.LastPass, want) || page.NextCost != cost {
		t.Errorf("ID %d history = %d %s, want %s with %+v", id, code, body, status, rows)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if estimate, ok := fields["next_restore"]; ok {
		t.Errorf("registration %d has at most one pass, got next_restore %s", id, estimate)
	}
	checkRegistrationFleet(t, mux, status, want)
}

func checkRegistrationStatus(t *testing.T, source string, got drill.Recoverability,
	status string, want *drill.Result) {
	t.Helper()
	if got.Database != "reports" || got.Status != status ||
		!reflect.DeepEqual(got.Latest, want) || !reflect.DeepEqual(got.LastPass, want) {
		t.Errorf("%s = %+v, want reports %s with latest and last pass %+v",
			source, got, status, want)
	}
}

func checkRegistrationFleet(t *testing.T, mux http.Handler, status string, want *drill.Result) {
	t.Helper()
	code, body := drillGet(t, mux, "/api/v1/fleet/recoverability")
	var got drill.FleetRecoverability
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	// The seeded member pool contains other passes. Only reports has control rows.
	passed := 0
	var median *float64
	if want != nil {
		passed, median = 1, want.RTOSeconds
	}
	if code != http.StatusOK || got.Total != len(drillFleetNames) || len(got.Errors) != 0 ||
		got.Passed != passed || got.Failed != 0 ||
		!reflect.DeepEqual(got.MedianRTOSeconds, median) {
		t.Errorf("fleet = %d %s, want %d passes and timing from %+v only",
			code, body, passed, want)
	}
	found := 0
	for _, rec := range got.Databases {
		if rec.Database == "reports" {
			found++
			checkRegistrationStatus(t, "fleet", rec, status, want)
		}
	}
	if found != 1 {
		t.Errorf("fleet contains %d reports entries, want one", found)
	}
}
