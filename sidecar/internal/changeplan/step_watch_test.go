package changeplan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

type stepCounters struct {
	before, after verify.CounterWindow
	cut           time.Time
	err           error
}

func (c stepCounters) Window(_ context.Context, ids []int64, from, to time.Time,
	width time.Duration) (verify.CounterWindow, error) {
	if len(ids) != 1 || ids[0] != 101 || !to.After(from) || width <= 0 {
		return verify.CounterWindow{}, errors.New("invalid watch window or scope")
	}
	if to.Equal(c.cut) {
		return c.before, c.err
	}
	if from.Equal(c.cut) {
		return c.after, c.err
	}
	return verify.CounterWindow{}, errors.New("wrong cut")
}

func testCounters(cut time.Time) stepCounters {
	window := func(ms, blocks float64) verify.CounterWindow {
		series := verify.Series{101: []verify.Bucket{}}
		for i := range 30 {
			series[101] = append(series[101], verify.Bucket{Calls: 4, TotalMs: ms, Blocks: blocks,
				Start: cut.Add(time.Minute * time.Duration(i))})
		}
		return verify.CounterWindow{Series: series}
	}
	return stepCounters{before: window(20, 100), after: window(23, 50), cut: cut}
}

func TestPlanWatchOverridesHealthyGenericResult(t *testing.T) {
	f := newEngineFixture(t, "plan_guardrail")
	f.clock.Add(time.Since(f.clock.Now()))
	p := f.approved(chain(2, 101))
	f.tick()
	f.tick()
	s := f.get(p.ID).Steps[0]
	now := f.clock.Now()
	d := NewDBVerdicts(f.pool)
	d.counters = testCounters(*s.Runtime.ExecutedAt)
	f.engine.cfg.Verdicts = d
	if err := verify.NewOutcomeStore(f.pool).RecordVerdict(f.ctx, verify.Outcome{
		ActionLogID: *s.Runtime.ActionLogID, Verdict: "improved", Reason: "general health",
		DecidedAt: &now}); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(35 * time.Minute)
	f.tick()
	f.tick()
	rt := f.step1(p.ID)
	if rt.Verdict != OutcomeRegressed || rt.State != StateReverted || f.manual.callCount() != 1 {
		t.Fatalf("guardrail ignored: %+v", rt)
	}
	for _, ev := range f.events(p.ID) {
		if ev.Detail["contract_hash"] == p.PlanHash && ev.Detail["measurement"] != nil {
			return
		}
	}
	t.Fatal("no measurement tied to approved hash")
}

func TestStepWatchBoundariesAndUnavailableEvidence(t *testing.T) {
	s := chain(1, 101).Steps[0]
	cut := time.Now()
	s.Runtime.ExecutedAt = &cut
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		change  func(*Step, *stepCounters)
		verdict string
	}{
		{"guardrail breached", func(*Step, *stepCounters) {}, "regressed"},
		{"guardrail equal", func(s *Step, c *stepCounters) {
			s.Guardrails[0].MaxRegressPct = 15
		}, "improved"},
		{"sparse calls", func(s *Step, c *stepCounters) {
			s.MinEvidence.MinCalls = 121
		}, "insufficient_evidence"},
		{"sparse samples", func(s *Step, c *stepCounters) {
			after := append([]verify.Bucket(nil), c.after.Series[101]...)
			for i := 14; i < len(after); i++ {
				after[i].Calls = 0
			}
			c.after.Series = verify.Series{101: after}
		}, "insufficient_evidence"},
		{"epoch", func(s *Step, c *stepCounters) { c.after.EpochBreak = true }, "insufficient_evidence"},
		{"missing", func(s *Step, c *stepCounters) { c.before.Series = nil }, "insufficient_evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step, c := s, testCounters(cut)
			step.Guardrails = append([]Guardrail(nil), s.Guardrails...)
			tc.change(&step, &c)
			result, err := measureTargets(ctx, c, step, cut.Add(35*time.Minute))
			if err != nil || result.Verdict != tc.verdict || len(result.Detail) == 0 {
				t.Fatalf("step measurement: %+v %v", result, err)
			}
		})
	}
	c := testCounters(cut)
	c.err = errors.New("connection lost")
	if _, err := measureTargets(ctx, c, s, cut.Add(35*time.Minute)); err == nil ||
		!strings.Contains(err.Error(), "connection lost") {
		t.Fatalf("lost read error: %v", err)
	}
}
