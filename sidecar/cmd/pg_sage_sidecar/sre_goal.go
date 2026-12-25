package main

import (
	"context"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/sre/slo"
)

// Goal notifications depend on measurements, independently of whether
// the operator asked the investigator to open an investigation.
func (s *sreSignals) goalProblem(st slo.Status) (rca.MeasuredProblem, bool) {
	owner := s.owners[st.Name]
	if st.Kind != slo.KindApp || st.Name == "" || (owner != "" && owner != s.name) ||
		(st.Source != slo.SourcePush && st.Source != slo.SourcePrometheus) {
		return rca.MeasuredProblem{}, false
	}
	active := st.State == slo.StatePage && st.BurnStartedAt != nil
	known := active || st.State == slo.StateOK || st.State == slo.StateTicket
	for _, rule := range st.Rules {
		if !active && rule.Severity == slo.SeverityPage && rule.Unknown != "" {
			known = false
		}
	}
	evidence := "No fast burn is active."
	if active {
		evidence = fmt.Sprintf("The %s measurement is burning fast. Check changes since %s.",
			st.Source, st.BurnStartedAt.UTC().Format(time.RFC3339))
	}
	return rca.MeasuredProblem{Signal: "goal_missed", Subject: st.Name,
		Title: st.Name + " fails too often.", Evidence: evidence, At: st.EvaluatedAt,
		Known: known, Active: active, ClearAfter: time.Minute,
		Recovery: "The goal is below the fast level again."}, true
}

func (s *sreSignals) observeGoal(ctx context.Context, st slo.Status) error {
	p, ok := s.goalProblem(st)
	if !ok || s.goal == nil {
		return nil
	}
	return s.goal(ctx, p)
}
