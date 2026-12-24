package handoff

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

func submitted() *coordinator.View {
	v := measured()
	v.Plan = &bridge.Link{Status: "proposed", StepState: "pending", PlanID: 9223372036854775807,
		PlanHash: strings.Repeat("e", 64), Revision: strings.Repeat("d", 64),
		ExpiresAt: at.Add(time.Hour)}
	d := &v.Discovery
	d.Pilot = &coordinator.Pilot{Status: "proposed", AdvisoryOnly: true, Database: "sale",
		RunID: v.RunID, QueryID: d.QueryID, Revision: v.Plan.Revision, From: *d.From, To: *d.To,
		Ratio: d.Ratio, Calls: d.Calls, Proposal: &coordinator.IndexAdvice{
			Target: "public.jobs", SQL: "PRIVATE", RollbackSQL: "PRIVATE",
		}}
	return v
}

func TestDistinguishAdviceFromSubmissionAndAuthority(t *testing.T) {
	v := submitted()
	v.Reason = "PRIVATE"
	v.Plan.Detail = "PRIVATE"
	a := Build("sale", v, at)
	if a.Task != "review" || a.Owner != "operator" || a.Change != "pending" ||
		a.PlanID != "9223372036854775807" || a.Target != "public.jobs" ||
		!a.CheckAt.Equal(v.Plan.ExpiresAt) {
		t.Fatalf("submission %+v", a)
	}
	v.Plan = nil
	v.Stages = []coordinator.Stage{{Name: "proposal", State: "skipped",
		Output: json.RawMessage(`{"skip_code":"disabled"}`)}}
	b := Build("sale", v, at)
	if b.Task != "review" || b.Change != "held" || b.PlanID != "" || b.Target != "public.jobs" ||
		!strings.Contains(strings.ToLower(b.Detail), "disabled") {
		t.Fatalf("advice %+v", b)
	}
	asJSON, err := json.Marshal([]Brief{a, b})
	if err != nil || strings.Contains(string(asJSON), "PRIVATE") {
		t.Fatal("handoff leaked untrusted text", err)
	}
}

func TestMissingOrConflictingAuthorityCannotYieldPlanLink(t *testing.T) {
	for i, change := range []func(*coordinator.View){
		func(v *coordinator.View) { v.RunID++ },
		func(v *coordinator.View) { v.Discovery.Pilot = nil },
		func(v *coordinator.View) { v.Discovery.Pilot.Database = "shadow" },
		func(v *coordinator.View) { v.Discovery.Pilot.QueryID = "9" },
		func(v *coordinator.View) { v.Discovery.Pilot.To = at },
		func(v *coordinator.View) { v.Discovery.Pilot.Proposal = nil },
		func(v *coordinator.View) { v.Plan.Revision = "another" },
		func(v *coordinator.View) { v.Plan.PlanHash = "" },
		func(v *coordinator.View) { v.Plan.PlanID = 0 },
		func(v *coordinator.View) { v.Plan.ActionID = new(int64) },
	} {
		v := submitted()
		change(v)
		b := Build("sale", v, at)
		if b.PlanID != "" || b.Target != "" || b.Change != "unknown" || b.Owner != "operator" {
			t.Errorf("trusted mismatched plan %d %+v", i, b)
		}
	}
	for _, b := range []Brief{Build("sale", nil, at), Build("", submitted(), at),
		Build("sale", &coordinator.View{}, at)} {
		if b.RunID != "" || b.Task != "refresh" || b.Change != "unknown" {
			t.Fatalf("invalid scope should not look idle %+v", b)
		}
	}
}

func TestPlanLifecycleDoesNotMistakeAWatchForBenefit(t *testing.T) {
	cases := []struct {
		plan, step, verdict, owner, task, change string
		executed                                 bool
	}{
		{"proposed", "pending", "", "operator", "review", "pending", false},
		{"approved", "queued", "", "pg_sage", "observe", "pending", false},
		{"running", "awaiting_approval", "", "operator", "review", "pending", false},
		{"running", "judging", "", "pg_sage", "observe", "monitoring", true},
		{"running", "executed", "", "pg_sage", "observe", "monitoring", true},
		{"running", "reverting", "regressed", "pg_sage", "observe", "monitoring", true},
		{"halted", "reverted", "regressed", "operator", "verify", "reverted", true},
		{"halted", "halted", "regressed", "operator", "recover", "settled", true},
		{"halted", "failed", "", "operator", "inspect", "unknown", false},
		{"completed", "kept", "inconclusive", "operator", "verify", "settled", true},
		{"completed", "kept", "improved", "none", "none", "settled", true},
		{"completed", "kept", "no_change", "none", "none", "settled", true},
		{"rejected", "pending", "", "none", "none", "held", false},
		{"cancelled", "pending", "", "none", "none", "held", false},
		{"voided", "pending", "", "operator", "refresh", "held", false},
		{"unknown", "ghost", "", "operator", "inspect", "unknown", false},
	}
	for _, tc := range cases {
		v := submitted()
		v.Plan.Status, v.Plan.StepState, v.Plan.Verdict = tc.plan, tc.step, tc.verdict
		id := int64(9007199254740999)
		if tc.executed {
			v.Plan.ActionID = &id
		}
		b := Build("sale", v, at)
		if b.Change != tc.change || b.Owner != tc.owner || b.Task != tc.task || b.Heading == "" ||
			b.Detail == "" || tc.executed && b.ActionID != "9007199254740999" {
			t.Errorf("case %+v: %+v", tc, b)
		}
	}
}

func TestExpiryAndLossOfProof(t *testing.T) {
	v := submitted()
	for _, clock := range []time.Time{v.Plan.ExpiresAt, v.Plan.ExpiresAt.Add(time.Second)} {
		b := Build("sale", v, clock)
		if b.Task != "refresh" || b.Change != "held" || b.Owner != "operator" {
			t.Fatalf("stale approval %+v", b)
		}
	}
	v.Plan.Expired = true
	if b := Build("sale", v, at); b.Task != "refresh" {
		t.Errorf("server expiry %+v", b)
	}
	v.Plan.Status, v.Plan.StepState = "running", "judging"
	if b := Build("sale", v, at); b.Change != "unknown" || b.Task != "inspect" {
		t.Errorf("claimed execution with no record %+v", b)
	}
	v.Plan.ActionID = new(int64)
	*v.Plan.ActionID = 24
	if b := Build("sale", v, at); b.Change != "monitoring" || b.Owner != "pg_sage" {
		t.Errorf("expired proposal should not suppress watch %+v", b)
	}
}

func TestInvestigationControlAndWaitStates(t *testing.T) {
	wake := at.Add(27 * time.Minute)
	v := &coordinator.View{RunID: 3, Deadline: at.Add(2 * time.Hour), NextWake: &wake}
	for _, tc := range []struct{ state, owner, task string }{
		{"queued", "pg_sage", "observe"}, {"investigating", "pg_sage", "observe"},
		{"waiting_observation", "pg_sage", "observe"}, {"waiting_operator", "admin", "review"},
		{"cancelled", "none", "none"}, {"expired", "operator", "refresh"},
		{"inconclusive", "operator", "inspect"}, {"concluded", "operator", "inspect"},
	} {
		v.State = tc.state
		b := Build("sale", v, at)
		if b.Owner != tc.owner || b.Task != tc.task || b.Change != "held" || b.Missing == "" ||
			b.Comparison != nil || b.PlanID != "" {
			t.Errorf("state %s %+v", tc.state, b)
		}
		if tc.state == "waiting_observation" && (b.CheckAt == nil || !b.CheckAt.Equal(wake)) {
			t.Fatal("lost next wake")
		}
	}
	v.State = "waiting_observation"
	v.NextWake = nil
	if b := Build("sale", v, at); b.Owner != "operator" || b.Task != "inspect" {
		t.Errorf("invented observation schedule %+v", b)
	}
}

func TestLockFailureAndAdvisoryPostures(t *testing.T) {
	v := submitted()
	v.Plan = nil
	p := v.Discovery.Pilot
	p.Status, p.Proposal = "observe", nil
	p.Decision = "Wait for conflicting table locks to clear, then recheck the target."
	b := Build("sale", v, at)
	if b.Change != "held" || b.Owner != "operator" || b.Task != "inspect" ||
		!strings.Contains(strings.ToLower(b.Heading), "lock") {
		t.Fatal("no inspection guidance", b)
	}
	v.State = "inconclusive"
	v.Stages = []coordinator.Stage{{Name: "failure", State: "failed",
		Output: json.RawMessage(`{"error_class":"connection","retryable":true}`)}}
	v.Discovery = coordinator.Discovery{}
	b = Build("sale", v, at)
	if b.Owner != "operator" || b.CheckAt != nil || b.Task != "inspect" ||
		!strings.Contains(strings.ToLower(b.Detail), "connection") {
		t.Fatal("connection failure must not promise retries", b)
	}
}
