package policy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

// "Do safe things and tell me" must never do less than "Ask me first". The
// ledger starts every class at L1, which only observes, so a permission that
// allows a change must either run it or ask. No concurrent access tests: the
// gate shares no state between calls and the limiter is a fixed value.

// actLimiter answers like the ledger: limit is what it earned, permitted is
// what it allows when a person's permission stands in for an unset level.
type actLimiter struct {
	limit, permitted AutonomyLimit
	err              error
}

func (l actLimiter) Governs(ActionRequest) bool { return true }

func (l actLimiter) Limit(context.Context, ActionRequest) (AutonomyLimit, error) {
	return l.limit, l.err
}

func (l actLimiter) PermittedLimit(context.Context, ActionRequest) (AutonomyLimit, error) {
	return l.permitted, l.err
}

// earnedOnly is a ledger that knows nothing about permissions.
type earnedOnly struct{ limit AutonomyLimit }

func (l earnedOnly) Governs(ActionRequest) bool { return true }

func (l earnedOnly) Limit(context.Context, ActionRequest) (AutonomyLimit, error) {
	return l.limit, nil
}

// ungoverned is a ledger that leaves the class to the trust ramp.
type ungoverned struct{ actLimiter }

func (ungoverned) Governs(ActionRequest) bool { return false }

var actNow = time.Date(2026, 7, 26, 2, 0, 0, 0, time.UTC)

func actRuntime(level permission.Permission) RuntimeState {
	return RuntimeState{ExecutorEnabled: true, TrustLevel: TrustAutonomous,
		ExecutionMode: ExecutionAuto, Tier3Safe: true,
		Permission: &permission.Record{Level: level, Source: "settings",
			LearningStarted: actNow.Add(-30 * 24 * time.Hour)}}
}

func freshLedger() actLimiter {
	return actLimiter{limit: AutonomyLimit{Level: 1, Granted: 1, Class: "analyze"},
		permitted: AutonomyLimit{Level: 3, Granted: 1, Class: "analyze"}}
}

func actGate(rt RuntimeState, ledger AutonomyLimiter) Gate {
	doc := UnattendedProfile()
	doc.MaintenanceWindows = []string{"always"}
	return NewGate(GateConfig{
		Runtime:     func(context.Context, ActionRequest) (RuntimeState, error) { return rt, nil },
		ValidateSQL: func(string) error { return nil },
		Policy:      func(context.Context, ActionRequest) (Document, error) { return doc, nil },
		Usage: func(context.Context, ActionRequest) (LimitUsage, error) {
			return LimitUsage{}, nil
		},
		Autonomy: ledger,
		RecordDecision: func(context.Context, ActionRequest, Decision) (string, error) {
			return "decision-1", nil
		},
		Now: func() time.Time { return actNow },
	})
}

func analyzeRequest() ActionRequest {
	return ActionRequest{SQL: `ANALYZE "public"."orders"`, Feature: string(ChangeAnalyze),
		TargetObjs: []string{"public.orders"},
		Contract: &ActionContract{ActionType: "analyze_table", RiskTier: RiskSafe,
			RollbackClass: RollbackNoRollbackNeeded}}
}

func actIndexRequest() ActionRequest {
	return ActionRequest{Feature: string(ChangeIndex),
		SQL:        "CREATE INDEX CONCURRENTLY orders_customer_idx ON public.orders (customer_id)",
		TargetObjs: []string{"public.orders"},
		Contract: &ActionContract{ActionType: "create_index_concurrently",
			RiskTier: RiskModerate, RollbackClass: RollbackReversible}}
}

func TestActRunsUpkeepOnAnUntouchedLedger(t *testing.T) {
	got := actGate(actRuntime(permission.ActFor), freshLedger()).
		Authorize(t.Context(), analyzeRequest())
	assertDecision(t, got, VerdictExecute, ReasonAutonomyL3)
}

func TestActAsksWhenAnotherLimitHoldsTheChange(t *testing.T) {
	demoted := freshLedger()
	demoted.permitted = AutonomyLimit{Level: 1, Granted: 1, Class: "analyze"}
	signal := freshLedger()
	signal.permitted = AutonomyLimit{Level: 1, Granted: 1, Downgraded: true,
		Reasons: []string{"ha_degraded"}}
	for _, tc := range []struct {
		name   string
		ledger AutonomyLimiter
		change func(*RuntimeState)
		detail string
	}{
		{"demoted class", demoted, nil, "autonomy L1"},
		{"safety signal", signal, nil, "ha_degraded"},
		{"ledger without permissions", earnedOnly{demoted.limit}, nil, "autonomy L1"},
		{"trust ramp not elapsed", ungoverned{freshLedger()}, nil, "trust.ramp_start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := actRuntime(permission.ActFor)
			if tc.change != nil {
				tc.change(&rt)
			}
			got := actGate(rt, tc.ledger).Authorize(t.Context(), analyzeRequest())
			assertDecision(t, got, VerdictQueueApproval, ReasonApprovalRequired)
			if !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("detail %q does not say why (%s)", got.Detail, tc.detail)
			}
		})
	}
}

// trust.tier3_safe is on by default, so somebody turned it off: the change is
// held, not asked about on every cycle (docs/policy-gate.md, step 13).
func TestActHoldsSafeChangesThatSomebodySwitchedOff(t *testing.T) {
	rt := actRuntime(permission.ActFor)
	rt.Tier3Safe = false
	assertDecision(t, actGate(rt, freshLedger()).Authorize(t.Context(), analyzeRequest()),
		VerdictBlocked, ReasonTrustRampNotSatisfied)
}

func TestActIndexNeedsASwitchAndAWindowElseItAsks(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		moderate, configured, open bool
		verdict                    Verdict
		reason                     Reason
	}{
		{"defaults", false, false, false, VerdictQueueApproval, ReasonApprovalRequired},
		{"no window set", true, false, false, VerdictQueueApproval, ReasonApprovalRequired},
		{"window closed", true, true, false, VerdictBlocked, ReasonOutsideMaintenanceWindow},
		{"window open", true, true, true, VerdictExecute, ReasonAutonomyL3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := actRuntime(permission.ActFor)
			rt.Tier3Moderate, rt.WindowConfigured = tc.moderate, tc.configured
			rt.InConfiguredWindow = tc.open
			if tc.open {
				rt.TrustWindow = "always"
			}
			rt.IndexSpace = &IndexSpace{Bytes: 1 << 20, State: permission.SpaceEnough}
			got := actGate(rt, freshLedger()).Authorize(t.Context(), actIndexRequest())
			assertDecision(t, got, tc.verdict, tc.reason)
		})
	}
}

func TestActLiftsNoStopNorAnotherPermission(t *testing.T) {
	stopped := actRuntime(permission.ActFor)
	stopped.EmergencyStop = true
	assertDecision(t, actGate(stopped, freshLedger()).Authorize(t.Context(), analyzeRequest()),
		VerdictBlocked, ReasonEmergencyStop)

	assertDecision(t, actGate(actRuntime(permission.Watch), freshLedger()).
		Authorize(t.Context(), analyzeRequest()), VerdictObserveOnly, ReasonObserveOnly)
	assertDecision(t, actGate(actRuntime(permission.AskMe), freshLedger()).
		Authorize(t.Context(), analyzeRequest()), VerdictQueueApproval, ReasonApprovalRequired)

	none := actRuntime(permission.ActFor)
	none.Permission = nil
	assertDecision(t, actGate(none, freshLedger()).Authorize(t.Context(), analyzeRequest()),
		VerdictObserveOnly, ReasonAutonomyLevel)

	broken := freshLedger()
	broken.err = errors.New("ledger read timed out")
	got := actGate(actRuntime(permission.ActFor), broken).Authorize(t.Context(), analyzeRequest())
	assertDecision(t, got, VerdictBlocked, ReasonAutonomyUnavailable)
	if !strings.Contains(got.Detail, "timed out") {
		t.Fatalf("detail %q hides the read error", got.Detail)
	}
}

// The stop switch also turns the executor off, and "executor disabled" sends
// a person to the wrong setting.
func TestAStopIsNamedBeforeADisabledExecutor(t *testing.T) {
	rt := actRuntime(permission.AskMe)
	rt.ExecutorEnabled, rt.EmergencyStop = false, true
	req := analyzeRequest()
	req.OperatorApproved = true
	assertDecision(t, actGate(rt, freshLedger()).Authorize(t.Context(), req),
		VerdictBlocked, ReasonEmergencyStop)
}
