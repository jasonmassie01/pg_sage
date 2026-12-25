package policy

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

// Immutable snapshots. Concurrent reservation is exercised by the gate's budget lock tests.
func TestStorageChargeSaturatesAndShortHoldsHumanApproval(t *testing.T) {
	space := &IndexSpace{State: permission.SpaceShort, Bytes: 100}
	req := ActionRequest{OperatorApproved: true,
		Contract: &ActionContract{RiskTier: RiskModerate, ActionType: "create_index_concurrently"}}
	d, stop := permissionHold(RuntimeState{IndexSpace: space}, req)
	if !stop || d.Reason != ReasonNoSpace || d.Verdict != VerdictBlocked {
		t.Fatalf("operator overrode measured shortage %+v", d)
	}
	for _, tc := range []struct{ spent, bytes, want int64 }{
		{100, 100, 200}, {math.MaxInt64, 1, math.MaxInt64}, {10, -1, math.MaxInt64}, {0, 0, 0},
	} {
		if got := chargeStorage(tc.spent, &IndexSpace{Bytes: tc.bytes}); got != tc.want {
			t.Fatalf("charge %+v = %d", tc, got)
		}
	}
	if chargeStorage(13, nil) != 13 {
		t.Fatal("non-index charged")
	}
}

func TestPermissionRequiresReviewBeyondSharedTeamLimits(t *testing.T) {
	now := time.Date(2026, 7, 26, 2, 0, 0, 0, time.UTC)
	runtime := RuntimeState{
		ExecutorEnabled: true, TrustLevel: TrustAutonomous, ExecutionMode: ExecutionAuto,
		Tier3Safe: true, Tier3Moderate: true, RampStart: now.Add(-60 * 24 * time.Hour),
		Permission: &permission.Record{Level: permission.ActFor, LearningStarted: now.Add(-60 * 24 * time.Hour)},
		IndexSpace: &IndexSpace{State: permission.SpaceEnough, Bytes: 10}, InConfiguredWindow: true,
	}
	doc := StaffedProfile()
	doc.MaintenanceWindows = []string{"always"}
	doc.Budgets.StorageBytes = NewBudgetLimit(100)
	doc.BlastRadius.MaxRowsRewritten = 10
	for _, tc := range []struct {
		spent, rows int64
		want        Verdict
		reason      Reason
	}{
		{90, 10, VerdictExecute, ReasonAuthorized},
		{91, 10, VerdictQueueApproval, ReasonBudgetExceeded},
		{90, 11, VerdictQueueApproval, ReasonBlastRadiusExceeded},
	} {
		fixture := gateFixture{runtime: runtime, runtimeSet: true, now: now, policy: doc,
			usage: LimitUsage{StorageBytes: tc.spent, RowsRewritten: tc.rows}}
		gate := newTestGate(t, fixture)
		req := validIndexRequest()
		assertDecision(t, gate.Authorize(context.Background(), req), tc.want, tc.reason)
		req.OperatorApproved = true
		assertDecision(t, gate.Authorize(context.Background(), req), VerdictExecute, ReasonOperatorApproved)
	}
}
