package main

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/slo"
)

func TestMeasuredGoalsHonorOwnersAndUnknownWindows(t *testing.T) {
	s := &sreSignals{name: "shop", owners: map[string]string{"pay": "shop"}}
	at := time.Now().UTC()
	st := slo.Status{Name: "pay", Source: slo.SourcePush, Kind: slo.KindApp, State: slo.StatePage,
		BurnStartedAt: &at, EvaluatedAt: at}
	p, ok := s.goalProblem(st)
	if !ok || !p.Known || !p.Active || p.Signal != "goal_missed" || p.Subject != "pay" {
		t.Fatal("missed paid goal with investigations off", p)
	}
	st.Source = slo.SourcePrometheus
	st.State = slo.StateTicket
	st.Rules = []slo.RuleResult{{Severity: slo.SeverityPage, Unknown: "no_data"}}
	if p, ok := s.goalProblem(st); !ok || p.Known {
		t.Fatal("unknown window closed goal", p)
	}
	st.State = slo.StateOK
	st.Rules = nil
	if p, ok := s.goalProblem(st); !ok || !p.Known || p.Active {
		t.Fatal("clean goal held", p)
	}
	st.Kind = slo.KindProxy
	if _, ok := s.goalProblem(st); ok {
		t.Fatal("proxy became notification")
	}
	st.Kind = slo.KindApp
	s.name = "not-owner"
	if _, ok := s.goalProblem(st); ok {
		t.Fatal("duplicate notification")
	}
}
