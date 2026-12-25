package coordinator

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

func TestImpactRanksAddedTimeBeforeRecentTotal(t *testing.T) {
	c, _ := fixture(t)
	seedImpact(t, c,
		impactPair{0, 1, 12000, 12000, 12000, 24000}, // +12,000 ms at 2x.
		impactPair{0, 2, 100, 100, 5000, 20000},      // +15,000 ms at 4x.
		impactPair{0, 3, 10, 1, 10, 30},              // +29 ms at 30x.
	)
	d, err := queryChange(t.Context(), histstore.NewMonitored(c.Pool))
	if err != nil || d.QueryID != "2" || d.Ratio != 4 || d.Calls != 5000 || d.PriorCalls != 100 ||
		d.RecentExecMS == nil || *d.RecentExecMS != 20000 || d.PriorExecMS != 100 {
		t.Fatalf("wrong added-time winner %+v %v", d, err)
	}
}

func TestImpactCannotBorrowAnotherDatabasesBaseline(t *testing.T) {
	c, id := fixture(t)
	seedImpact(t, c,
		impactPair{0, 75, 100, 1000, 100, 2000},
		impactPair{76, 75, 100, 100, 100, 500},
	)
	_, err := c.Pool.Exec(t.Context(), `DELETE FROM sage.query_rollup_hourly
 WHERE database_id IS NULL AND hour=date_trunc('hour',now(),'UTC')-interval '2 hours'`)
	if err != nil {
		t.Fatal(err)
	}
	v := startWaiting(t, c, id)
	if v.Discovery.QueryID != "" || v.Discovery.Pilot != nil || v.Plan != nil ||
		v.Observation.Collection.ObservedHours != 1 {
		t.Fatalf("borrowed a prior hour: %+v %+v", v.Discovery, v.Observation.Collection)
	}
	_, err = c.Pool.Exec(t.Context(), `INSERT INTO sage.query_rollup_hourly
 (queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,temp_blks_read,
  temp_blks_written,epoch_break,pairs)
 VALUES(75,date_trunc('hour',now(),'UTC')-interval '2 hours',100,1000,1,1,1,1,1,false,2)`)
	if err != nil {
		t.Fatal(err)
	}
	if err = Control(t.Context(), c.Pool, c.Database, id, "resume"); err != nil {
		t.Fatal(err)
	}
	if err = c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	latest := readEpisode(t, c, id, "concluded")
	d := latest.Discovery
	if d.QueryID != "75" || d.PriorExecMS != 1000 || d.Ratio != 2 || latest.Plan != nil ||
		latest.Observation.Collection.ObservedHours != 2 {
		t.Fatalf("wrong scope after evidence arrived: %+v %+v", d, latest.Observation.Collection)
	}
}

func TestImpactProbeUsesOnlySelectedScope(t *testing.T) {
	c, _ := fixture(t)
	seedImpact(t, c, impactPair{0, 21, 100, 100, 100, 200},
		impactPair{71, 21, 100, 600, 100, 1200}, impactPair{72, 21, 100, 1, 100, 10000})
	var end Discovery
	if err := c.Pool.QueryRow(t.Context(), `SELECT date_trunc('hour',now(),'UTC')`).
		Scan(&end.To); err != nil {
		t.Fatal(err)
	}
	end.QueryID = "21"
	ep := episode{Coordinator: c, Discovery: end}
	check := func(want float64) {
		t.Helper()
		raw, err := ep.readProbe(t.Context(), "regression")
		var doc struct {
			Hours int     `json:"hours"`
			Calls int     `json:"calls"`
			Mean  float64 `json:"mean_ms"`
			Pair  []struct {
				Mean float64 `json:"mean_ms"`
			} `json:"completed_pair"`
		}
		if err != nil || json.Unmarshal(raw, &doc) != nil || doc.Hours != 2 || doc.Calls != 200 ||
			doc.Mean != 1.5*want || len(doc.Pair) != 2 || doc.Pair[0].Mean != want ||
			doc.Pair[1].Mean != 2*want {
			t.Fatalf("mixed probe for mean %g %+v %v", want, doc, err)
		}
	}
	check(1)
	st, err := histstore.NewMeta(c.Pool, 71)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(histstore.Register(c.Pool, c.Database, st))
	check(6)
}

func TestImpactPilotMustBelongToSelectedQuery(t *testing.T) {
	c, id := pilotDatabase(t)
	// Regression(seed) includes a usable index suggestion at 2.5x and +150 ms.
	// The busier 2x query has no matching recommendation or approval.
	seedImpact(t, c, impactPair{0, 411, 10, 10, 5000, 10000})
	if err := c.Run(t.Context(), rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "concluded")
	d := v.Discovery
	if d.QueryID != "411" || d.Ratio != 2 || d.Calls != 5000 || d.Pilot == nil ||
		d.Pilot.QueryID != "411" ||
		!d.Pilot.AdvisoryOnly || d.Pilot.Status != "observe" || d.Pilot.Proposal != nil || v.Plan != nil {
		t.Fatalf("wrong query supplied advice: query %s, pilot %+v, plan %+v", d.QueryID, d.Pilot, v.Plan)
	}
	var empty bool
	err := c.Pool.QueryRow(t.Context(), `SELECT NOT EXISTS(SELECT FROM sage.review_proposal)
 AND NOT EXISTS(SELECT FROM sage.action_log)`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("unexpected effect or approval request %v %v", empty, err)
	}
}
