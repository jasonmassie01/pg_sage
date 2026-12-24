package changeplan

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
	"github.com/pg-sage/sidecar/internal/verify"
)

// The pure checks share no state. The integration check uses the engine's live
// transaction path and an isolated database, with synthetic minute counters.
func TestSignedWatchFloorDoesNotDecay(t *testing.T) {
	cut := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		before, after, floor int
		ms                   float64
		want                 OutcomeAction
	}{
		{30, 14, 30, 5, ActionHaltAsk}, {30, 15, 30, 5, ActionHaltAsk},
		{30, 29, 30, 5, ActionHaltAsk}, {15, 30, 30, 5, ActionHaltAsk},
		{30, 15, 30, 20, ActionHaltAsk}, {30, 15, 0, 5, ActionHaltAsk},
		{30, 30, 30, 5, ActionKeep}, {30, 30, 30, 20, ActionRevertStep},
		{30, 15, 15, 5, ActionKeep}, {30, 14, 15, 5, ActionHaltAsk},
		{30, 15, 15, 20, ActionRevertStep}, {30, 0, 15, 5, ActionHaltAsk},
		{30, 30, 31, 5, ActionHaltAsk},
	} {
		s := pilotWatch(cut, 60)
		s.MinEvidence.MinSamples = tc.floor
		c := stepCounters{cut: cut,
			before: minuteWindow(cut.Add(-30*time.Minute), 30, tc.before, 10),
			after:  minuteWindow(cut, 30, tc.after, tc.ms)}
		now := cut.Add(35 * time.Minute)
		v, err := measureTargets(context.Background(), c, s, now)
		o, _, done := judgeOutcome(s, v, now)
		if err != nil || !done || s.ActionFor(o) != tc.want {
			t.Errorf("approved watch %+v produced %q / %q: %v", tc, v.Verdict, o, err)
		}
	}
}

func TestPilotDeadlineHonorsDecisionTime(t *testing.T) {
	cut := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		delta time.Duration
		want  Outcome
	}{{-time.Nanosecond, ""}, {0, OutcomeImproved}, {time.Nanosecond, OutcomeExpired},
		{15 * time.Minute, OutcomeExpired}} {
		s := pilotWatch(cut, 20)
		c := stepCounters{cut: cut,
			before: minuteWindow(cut.Add(-20*time.Minute), 20, 20, 10),
			after:  minuteWindow(cut, 20, 20, 5)}
		now := cut.Add(20*time.Minute + tc.delta)
		v, err := measureTargets(context.Background(), c, s, now)
		o, _, done := judgeOutcome(s, v, now)
		if err != nil || o != tc.want || done != (tc.want != "") {
			t.Errorf("deadline %+v, outcome %q, terminal %t: %v", tc, o, done, err)
		}
	}
}

func TestReviewSignsSampleCountBeforeApproval(t *testing.T) {
	r := reviewReceipt{Measurement: reviewMeasurement{Pilot: &evidence.Pilot{
		QueryID: "101", Proposal: &evidence.IndexAdvice{Target: "orders"}}}}
	p := r.plan("binding")
	if p.Steps[0].MinEvidence != (MinEvidence{MinCalls: 30, MinSamples: 15}) ||
		PlanHash(p) != p.PlanHash {
		t.Fatalf("pilot approval has wrong signed floor: %+v", p.Steps[0].MinEvidence)
	}
	old := r.plan("binding")
	old.Steps[0].MinEvidence.MinSamples = 30
	old.PlanHash = PlanHash(old)
	for _, approved := range []Plan{p, old} {
		rebuilt := r.approvedPlan("binding", approved.PlanHash)
		if rebuilt.PlanHash != approved.PlanHash || PlanHash(rebuilt) != approved.PlanHash ||
			rebuilt.Steps[0].MinEvidence != approved.Steps[0].MinEvidence {
			t.Fatalf("approval mismatch: %+v", rebuilt.Steps[0].MinEvidence)
		}
	}
	for _, floor := range []int{1, 14, 16, 29, 31} {
		altered := r.plan("binding")
		altered.Steps[0].MinEvidence.MinSamples = floor
		if r.approvedPlan("binding", PlanHash(altered)).PlanHash == PlanHash(altered) {
			t.Fatalf("reconstructed unauthorized floor %d", floor)
		}
	}
}

func TestEngineRefusesToRevertUnderApprovedSamples(t *testing.T) {
	f := newEngineFixture(t, "signed_watch")
	f.clock.Add(time.Since(f.clock.Now()))
	p := f.approved(chain(2, 101))
	f.tick()
	f.tick()
	s := f.get(p.ID).Steps[0]
	cut := *s.Runtime.ExecutedAt
	d := NewDBVerdicts(f.pool)
	d.counters = stepCounters{cut: cut,
		before: minuteWindow(cut.Add(-30*time.Minute), 30, 30, 10),
		after:  minuteWindow(cut, 30, 15, 20)}
	f.engine.cfg.Verdicts = d
	now := f.clock.Now()
	if err := verify.NewOutcomeStore(f.pool).RecordVerdict(f.ctx, verify.Outcome{
		ActionLogID: *s.Runtime.ActionLogID, Verdict: "improved", Reason: "unrelated health",
		DecidedAt: &now}); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(35 * time.Minute)
	f.tick()
	f.tick()
	rt := f.step1(p.ID)
	if rt.Verdict != OutcomeInconclusive || rt.State != StateHalted ||
		f.manual.callCount() != 1 || f.exec.rollbackCount() != 0 {
		t.Fatalf("unexpected verdict %+v, executions %d, reverts %d",
			rt, f.manual.callCount(), f.exec.rollbackCount())
	}
}
