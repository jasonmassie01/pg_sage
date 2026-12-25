package rca

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/signalid"
)

func TestLivePressureCountsUsableSlotsAndAvoidsEarlyPage(t *testing.T) {
	e := newTestEngine()
	cfg := defaultCfg()
	s := &collector.Snapshot{CollectedAt: time.Now(), System: collector.SystemStats{
		MaxConnections: 100, ClientBackends: 92, Pressure: &collector.SessionPressure{
			Used: 92, Usable: 97, Owner: "shop_web", LeftOpen: 80}}}
	sig := e.detectConnectionsHigh(s, nil, cfg)
	if sig == nil || sig.Severity != "warning" {
		t.Fatal(sig)
	}
	issues := e.runDecisionTrees([]*Signal{sig}, s, nil, cfg)
	if len(issues) != 1 || !strings.Contains(issues[0].RootCause, "shop_web") {
		t.Fatal(issues)
	}
	s.System.Pressure.Used = 97
	sig = e.detectConnectionsHigh(s, nil, cfg)
	if sig == nil || sig.Severity != "critical" {
		t.Fatal(sig)
	}
	s.System.Pressure.Used = 15
	if got := e.detectConnectionsHigh(s, nil, cfg); got != nil {
		t.Fatal(got)
	}
}

func TestConnectionLimitIsNotAlwaysServerExhaustion(t *testing.T) {
	e := newTestEngine()
	for scope, want := range map[string]string{"role": "warning", "database": "critical",
		"server": "critical"} {
		sig := &Signal{ID: signalid.LogConnectionRefused, FiredAt: time.Now(), Severity: want,
			Metrics: map[string]any{"limit_scope": scope}}
		rows := e.runLogDecisionTrees([]*Signal{sig})
		if len(rows) != 1 || rows[0].Severity != want || strings.Contains(rows[0].RootCause, "too many clients") {
			t.Fatal(scope, rows)
		}
	}
}

func TestWALRateIsEvidenceOnly(t *testing.T) {
	spike := Incident{SignalIDs: []string{signalid.WALGrowthSpike},
		CausalChain: []ChainLink{{Signal: signalid.WALGrowthSpike, Evidence: "30 MiB/min"}}}
	if len(withWALContext([]Incident{spike})) != 0 {
		t.Fatal("rate by itself opened an incident")
	}
	disk := Incident{SignalIDs: []string{signalid.LogDiskFull}}
	actual := withWALContext([]Incident{disk, spike})
	if len(actual) != 1 || len(actual[0].CausalChain) != 1 ||
		actual[0].CausalChain[0].Evidence != "30 MiB/min" {
		t.Fatal(actual)
	}
}
