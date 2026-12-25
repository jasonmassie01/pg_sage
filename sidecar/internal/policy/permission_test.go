package policy

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/permission"
)

// The gate's immutable fixture shares no state. Database and concurrent
// writers are exercised by the executor tests.
func TestPermissionBindsExplicitApprovals(t *testing.T) {
	for _, tc := range []struct {
		level permission.Permission
		yes   bool
		want  Verdict
	}{
		{"", false, VerdictObserveOnly},
		{"", true, VerdictObserveOnly},
		{"unknown", true, VerdictObserveOnly},
		{permission.Watch, true, VerdictObserveOnly},
		{permission.Watch, false, VerdictObserveOnly},
		{permission.AskMe, false, VerdictQueueApproval},
		{permission.AskMe, true, VerdictExecute},
	} {
		rt := RuntimeState{ExecutorEnabled: true, TrustLevel: TrustAdvisory,
			ExecutionMode: ExecutionAuto, Permission: &permission.Record{Level: tc.level}}
		gate := newTestGate(t, gateFixture{runtimeSet: true, runtime: rt})
		req := validIndexRequest()
		req.OperatorApproved = tc.yes
		got := gate.Authorize(context.Background(), req)
		if got.Verdict != tc.want || got.EvidenceID == "" {
			t.Errorf("permission %q approved=%t: %+v", tc.level, tc.yes, got)
		}
	}
}

func TestPermissionCannotGrantTeamRestrictedWork(t *testing.T) {
	req := validIndexRequest()
	rt := advisoryRuntime()
	rt.Permission = &permission.Record{Level: permission.AskMe}
	rt.EmergencyStop = true
	gate := newTestGate(t, gateFixture{runtimeSet: true, runtime: rt})
	assertDecision(t, gate.Authorize(t.Context(), req), VerdictBlocked, ReasonEmergencyStop)
	rt.EmergencyStop = false
	doc := UnattendedProfile()
	doc.AllowedChangeClasses = []ChangeClass{ChangeVacuum}
	doc.ApprovalRequiredClasses = nil
	gate = newTestGate(t, gateFixture{runtimeSet: true, runtime: rt, policy: doc})
	if got := gate.Authorize(t.Context(), req); got.Verdict != VerdictBlocked {
		t.Fatalf("team limit lifted by Ask: %+v", got)
	}
}

func TestStepBackAsksAgainWithoutGrantingAnyPermission(t *testing.T) {
	row := permission.Record{Level: permission.ActFor, Review: permission.ReviewKinds{Index: true}}
	req := validIndexRequest()
	rt := RuntimeState{ExecutorEnabled: true, TrustLevel: TrustAutonomous,
		ExecutionMode: ExecutionAuto, Permission: &row}
	gate := newTestGate(t, gateFixture{runtimeSet: true, runtime: rt})
	got := gate.Authorize(t.Context(), req)
	text, _ := permission.Words(permission.SteppedBackAsks)
	if got.Verdict != VerdictQueueApproval || got.Reason != ReasonApprovalRequired || got.Detail != text {
		t.Fatalf("expected a question after repeated undos: %+v", got)
	}
	req.OperatorApproved = true
	assertDecision(t, gate.Authorize(t.Context(), req), VerdictExecute, ReasonOperatorApproved)
	row.Level = permission.Watch
	if got := gate.Authorize(t.Context(), req); got.Verdict != VerdictObserveOnly {
		t.Fatalf("approval lifted Watch: %+v", got)
	}
}
