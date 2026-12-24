package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestStableControlChoice(t *testing.T) {
	all := []member{{Name: "one", Reachable: true}, {Name: "two", Reachable: true, HasUsers: true}}
	name, wait, _ := chooseControl(all, "")
	if name != "two" || len(wait) > 0 {
		t.Fatalf("upgrade %q %v", name, wait)
	}
	all[0].Reachable = false
	name, wait, _ = chooseControl(all, "")
	if name != "" || !slices.Equal(wait, []string{"one"}) {
		t.Fatalf("split %q %v", name, wait)
	}
	all[1].HasRow = true
	name, _, _ = chooseControl(all, "")
	if name != "two" {
		t.Fatalf("persisted control %q", name)
	}
	name, wait, _ = chooseControl(all, "one")
	if name != "" || !slices.Equal(wait, []string{"one"}) {
		t.Fatalf("pin ignored %q %v", name, wait)
	}
	all[0].Reachable = true
	all[0].HasRow = true
	name, _, warn := chooseControl(all, "")
	if name != "one" || !strings.Contains(warn, "one") || !strings.Contains(warn, "two") {
		t.Fatalf("copies %q %q", name, warn)
	}
	name, _, _ = chooseControl(all, "two")
	if name != "two" {
		t.Fatalf("pin %q", name)
	}
	if name, _, _ := chooseControl(nil, ""); name != "" {
		t.Fatalf("empty %q", name)
	}
}

func TestIndependentDatabaseIntervals(t *testing.T) {
	base := config.DefaultConfig()
	col, analysis := base.Collector.IntervalSeconds, base.Analyzer.IntervalSeconds
	for _, db := range []config.DatabaseConfig{
		{CollectorIntervalSeconds: 33, AnalyzerIntervalSeconds: 77},
		{},
	} {
		local := databaseExecConfig(base, db)
		if db.CollectorIntervalSeconds > 0 {
			if local.Collector.IntervalSeconds != 33 || local.Analyzer.IntervalSeconds != 77 {
				t.Fatalf("override lost: %d/%d", local.Collector.IntervalSeconds,
					local.Analyzer.IntervalSeconds)
			}
		} else if local.Collector.IntervalSeconds != col || local.Analyzer.IntervalSeconds != analysis {
			t.Fatal("zero erased the inherited interval")
		}
	}
	if base.Collector.IntervalSeconds != col || base.Analyzer.IntervalSeconds != analysis {
		t.Fatal("database mutated global schedule")
	}
}
