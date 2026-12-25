package handoff

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

func watching() *coordinator.View {
	v := submitted()
	id := int64(42)
	v.Plan.ActionID = &id
	v.Plan.Status, v.Plan.StepState = "running", "executed"
	return v
}

// Build is a pure projection. Parallel calls and mutation safety are checked
// in measurement_test.go. The bridge tests check timestamps on real plans.
func TestWatchSeparatesAutomaticWorkFromOverdueMeasurement(t *testing.T) {
	v := watching()
	v.Discovery.Pilot.Proposal.KeyAttributes = []coordinator.KeyAttribute{
		{Name: "account_id"}, {Name: "opened_at"},
	}
	until := at.Add(time.Minute)
	v.Plan.WatchUntil = &until
	for _, now := range []time.Time{at, until} {
		b := Build("sale", v, now)
		if b.CheckAt == nil || !b.CheckAt.Equal(until) || b.Change != "monitoring" ||
			b.Owner != "pg_sage" || b.Task != "observe" ||
			!strings.Contains(b.Detail, "No action") || b.Comparison.Check != "" ||
			strings.Join(b.Columns, "/") != "account_id/opened_at" {
			t.Fatalf("watch did not separate automatic and manual work %+v", b)
		}
	}
	b := Build("sale", v, until.Add(time.Second))
	if b.Task != "inspect" || b.Owner != "operator" || b.ActionID != "42" ||
		!strings.Contains(b.Heading, "overdue") || b.Change != "monitoring" {
		t.Fatalf("deadline before settlement %+v", b)
	}
	v.Plan.WatchUntil = nil
	b = Build("sale", v, at)
	if b.CheckAt != nil || b.Owner != "pg_sage" || !strings.Contains(b.Detail, "No action") {
		t.Fatalf("invented watch time %+v", b)
	}
}

func TestUnconfirmedReversalTakesPrecedenceOverEarlierVerdict(t *testing.T) {
	v := watching()
	v.Plan.Status, v.Plan.StepState = "halted", "failed"
	for _, earlier := range []string{"regressed", "improved", "inconclusive"} {
		v.Plan.Verdict = earlier
		b := Build("sale", v, at)
		if b.Owner != "operator" || b.Task != "recover" || b.Change != "settled" ||
			!strings.Contains(b.Heading, "rollback") || b.ActionID != "42" ||
			b.Comparison.Check != "" {
			t.Errorf("verdict hid a failed rollback %+v", b)
		}
	}
	v.Plan.StepState, v.Plan.Verdict, v.Plan.ActionID = "awaiting_approval", "", nil
	if b := Build("sale", v, at); b.Task == "review" || b.Change == "pending" {
		t.Errorf("closed plan looked actionable %+v", b)
	}
}

func TestNoConflictingDirectionWhenObservationIsAutomaticOrNotDue(t *testing.T) {
	v := measured()
	*v.Discovery.RecentExecMS, v.Discovery.Ratio = 120, 1.2
	if b := Build("sale", v, at); b.Task != "none" || b.Comparison.Check != "" {
		t.Errorf("instructed an engineer despite a below-threshold result %+v", b)
	}
	wake := at.Add(time.Hour)
	v.State, v.NextWake, v.Discovery = "waiting_observation", &wake, coordinator.Discovery{}
	v.Observation = &coordinator.ObservationView{RequiredHours: 2,
		Collection: &coordinator.CollectionView{
			State: "pending", ObservedHours: 1,
		}}
	b := Build("sale", v, at)
	if !strings.Contains(b.Detail, "1 of 2") || b.Owner != "pg_sage" || b.CheckAt == nil {
		t.Errorf("no observation progress %+v", b)
	}
	v.Observation.Collection.ObservedHours = -1
	if b := Build("sale", v, at); strings.Contains(b.Detail, "-1") {
		t.Errorf("accepted invalid counters %+v", b)
	}
	v.Observation.Collection.State = "expired"
	if b := Build("sale", v, at); b.Task != "refresh" || b.CheckAt != nil {
		t.Errorf("expired observation still scheduled %+v", b)
	}
}
