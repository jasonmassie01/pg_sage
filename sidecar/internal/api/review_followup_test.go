package api

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/followup"
)

func linkedReview(cut time.Time) *coordinator.View {
	end := cut.Truncate(time.Hour)
	start := end.Add(-2 * time.Hour)
	recent := 250.0
	id := int64(math.MaxInt64)
	v := &coordinator.View{RunID: 9007199254740997, State: "concluded", Revision: 1,
		Discovery: coordinator.Discovery{
			QueryID: "-9223372036854775808", Source: "sage.query_rollup_hourly",
			From: &start, To: &end, PriorExecMS: 500, RecentExecMS: &recent,
			PriorCalls: 500, Calls: 100, Ratio: 2.5, PriorPairs: 8, RecentPairs: 2,
		}}
	v.Plan = &bridge.Link{Status: "completed", StepState: "kept", PlanID: 9007199254740993,
		PlanHash: strings.Repeat("a", 64), Revision: strings.Repeat("b", 64),
		ActionID: &id, ExecutedAt: &cut, ActionOutcome: "success", Verdict: "improved"}
	d := &v.Discovery
	d.Pilot = &coordinator.Pilot{Status: "proposed", AdvisoryOnly: true, Database: "orders",
		RunID: v.RunID, QueryID: d.QueryID, Revision: v.Plan.Revision, From: start, To: end,
		Ratio: d.Ratio, Calls: d.Calls, Proposal: &coordinator.IndexAdvice{Target: "public.jobs"}}
	return v
}

// History concurrency, eviction and SQL errors are tested by followup. This test
// asserts the real scoped JSON path with cumulative samples and a late reversal.
func TestReviewFollowupChecksPeersAndRecovery(t *testing.T) {
	p := auditPool(t, "review_peers")
	cut := time.Now().UTC().Truncate(time.Minute).Add(-80 * time.Minute)
	v := linkedReview(cut)
	// 29 wholly observed one-minute differences at +1,200 ms = 34.8 s.
	tag, err := p.Exec(t.Context(), `INSERT INTO sage.query_store(
 captured_at,queryid,calls,total_exec_time,mean_exec_time,stats_epoch,plan_hash)
 SELECT $1::timestamptz+i*interval '1 minute',q,(100+i)*10,
  (100+i)*100 + CASE WHEN q=41 AND i>=0 THEN least(i,30)*1200 ELSE 0 END,
  1000,$1::timestamptz-interval '2 days','PRIVATE'
 FROM generate_series(-30,79) i CROSS JOIN (VALUES ($2::bigint),(41)) AS t(q)`,
		cut, int64(math.MinInt64))
	if err != nil || tag.RowsAffected() != 220 {
		t.Fatalf("fixture %v %v", err, tag)
	}
	r, err := investigationRecord(t.Context(), p, "orders", v)
	if err != nil || r.Handoff.Task != "inspect" || r.Handoff.Change != "settled" ||
		r.Handoff.Owner != "operator" || !strings.Contains(r.Handoff.Heading, "peer") ||
		!strings.Contains(r.Handoff.Detail, "improvement") || v.Plan.Verdict != "improved" {
		t.Fatalf("ignored peer or lost verdict %+v %v", r, err)
	}
	f := decodeFollowup(t, r)
	if f == nil || f.ActionID != "9223372036854775807" || f.QueryID != "-9223372036854775808" ||
		f.Observation == nil || f.Observation.State != "measured" || f.Observation.Target == nil ||
		f.Observation.Target.AfterMS != 10 || f.Observation.Peers == nil ||
		f.Observation.Peers.Slowest == nil || f.Observation.Peers.Slowest.QueryID != "41" ||
		f.Observation.Peers.Slowest.TimeChangeMS != 34800 || f.Recovery != nil {
		t.Fatalf("visible measurement %+v", f)
	}
	rb := cut.Add(40 * time.Minute)
	v.Plan.ActionOutcome, v.Plan.RolledBackAt = "rolled_back", &rb
	r, err = investigationRecord(t.Context(), p, "orders", v)
	if err != nil || r.Handoff.Task != "verify" || r.Handoff.Change != "reverted" {
		t.Fatal("reversal must outrank older measurements", err)
	}
	f = decodeFollowup(t, r)
	if f == nil || f.Recovery == nil || f.Recovery.State != "measured" ||
		f.Recovery.Peers.Slower != 0 || f.Recovery.Peers.Matched != 1 {
		t.Fatalf("recovery window %+v", f)
	}
}

func decodeFollowup(t *testing.T, r *reviewRecord) *followup.Report {
	t.Helper()
	body, err := json.Marshal(r)
	var x struct {
		After *followup.Report `json:"followup"`
	}
	if err != nil || json.Unmarshal(body, &x) != nil || strings.Contains(string(body), "PRIVATE") {
		t.Fatalf("unsafe followup %v", err)
	}
	return x.After
}

func TestReviewFollowupOnlyOnBoundLinks(t *testing.T) {
	p := auditPool(t, "review_scope")
	cut := time.Now().UTC().Add(-5 * time.Minute)
	read := func(v *coordinator.View) *followup.Report {
		t.Helper()
		r, err := investigationRecord(t.Context(), p, "orders", v)
		if err != nil {
			t.Fatal(err)
		}
		return decodeFollowup(t, r)
	}
	v := linkedReview(cut)
	if f := read(v); f == nil || f.Observation == nil || f.Observation.State != "waiting" {
		t.Fatalf("pending window %+v", f)
	}
	v.HistoryID = -2
	if f := read(v); f == nil || f.Observation != nil || !strings.Contains(f.Problem, "binding") {
		t.Fatalf("unbound history %+v", f)
	}
	v.Plan.ActionID = nil
	if f := read(v); f == nil || f.Problem == "" || f.ActionID != "" {
		t.Fatalf("missing action log %+v", f)
	}
	v.Plan.ExecutedAt, v.Plan.Verdict, v.Plan.StepState = nil, "", "pending"
	if f := read(v); f != nil {
		t.Fatalf("pending read %+v", f)
	}
	for _, mutate := range []func(*coordinator.View){
		func(v *coordinator.View) { v.Plan = nil },
		func(v *coordinator.View) { v.Plan.Revision = "other" },
		func(v *coordinator.View) { v.Discovery.Pilot.Database = "other" },
		func(v *coordinator.View) { v.Discovery.QueryID = "0" },
	} {
		v = linkedReview(cut)
		mutate(v)
		if f := read(v); f != nil {
			t.Errorf("unexpected read %+v", f)
		}
	}
}
