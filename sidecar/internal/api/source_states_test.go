package api

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

type migrationCoverageAttestor analyzer.Coverage

func (s migrationCoverageAttestor) ReviewCoverage() analyzer.Coverage { return analyzer.Coverage(s) }

func TestSourceStatesExplainMissingAndIncompleteChecks(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.LLM.Enabled = false
	mgr := fleet.NewManager(cfg)
	at := time.Now().Add(-time.Minute)
	add := func(name, coverage string) {
		a := &analyzer.Analyzer{}
		a.WithCoverageAttestor(migrationCoverageAttestor{Producer: "migration", At: at, State: coverage})
		mgr.RegisterInstance(&fleet.DatabaseInstance{Name: name, Analyzer: a,
			Status: &fleet.InstanceStatus{Connected: true, AnalyzerLastRun: at}})
	}
	add("one", analyzer.CoverageSuccess)
	add("two", analyzer.CoverageFailed)
	states := SourceStates(mgr, "all", "migration")
	if len(states) != 1 || states[0].State != "cannot" || !strings.Contains(states[0].Text, "two") ||
		states[0].CheckedAt == nil || !states[0].CheckedAt.Equal(at) {
		t.Fatalf("states=%+v", states)
	}
	own := SourceStates(mgr, "one", "migration")
	if len(own) != 1 || own[0].State != "on" {
		t.Fatal(own)
	}
	for _, s := range SourceStates(mgr, "one", "") {
		if s.Source == "custom" || s.Source == "advisor" {
			t.Fatalf("source not installed: %v", s)
		}
	}
	custom := SourceStates(mgr, "one", "custom")
	if len(custom) != 1 || custom[0].State != "off" || custom[0].Text != "You have not written any checks." {
		t.Fatal(custom)
	}
	if len(SourceStates(nil, "all", "")) != 0 {
		t.Fatal("claims checks without a manager")
	}
}

func TestSourceStatesWaitForFirstPoll(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := fleet.NewManager(cfg)
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "one", Status: &fleet.InstanceStatus{Connected: true}})
	got := SourceStates(mgr, "one", "migration")
	if len(got) != 1 || got[0].State != "waiting" || got[0].CheckedAt != nil {
		t.Fatal(got)
	}
	cfg.Migration.ActivityPolling = false
	got = SourceStates(mgr, "one", "migration")
	if len(got) != 1 || got[0].State != "off" || got[0].Href == "" {
		t.Fatal(got)
	}
}
