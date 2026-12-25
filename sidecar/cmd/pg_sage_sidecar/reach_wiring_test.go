package main

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/reach"
)

func TestReachStatusRecoversWithoutAnAnalysisCycle(t *testing.T) {
	now := time.Now()
	inst := healthInstance("shop", fleet.InstanceStatus{Connected: true, FindingsOpen: 3})
	var p reach.Probe
	s := p.Observe(now, now, reach.Refused)
	updateReach(inst, s)
	if !inst.SnapshotStatus().Connected {
		t.Fatal("flapped on one failure")
	}
	s = p.Observe(now.Add(time.Minute), now.Add(time.Minute), reach.Refused)
	updateReach(inst, s)
	if v := inst.SnapshotStatus(); v.Connected || v.FindingsOpen != 3 || v.Reach.Failures != 2 {
		t.Fatal("wrong status", v)
	}
	e := reachEvent("shop", s)
	if e.Data["urgency"] != "now" || !strings.Contains(e.Body, "your app may be down") {
		t.Fatalf("missing consequence: %+v", e)
	}
	if e.Data["database"] != "shop" || e.Resolve || e.DedupKey != "database_unreachable:shop" ||
		!strings.Contains(e.Subject, "cannot reach shop") {
		t.Fatal(e)
	}
	updateReach(inst, p.Observe(now, now, ""))
	if v := inst.SnapshotStatus(); !v.Connected || v.Error != "" {
		t.Fatal(v)
	}
	s = p.Observe(now.Add(2*time.Minute), now.Add(2*time.Minute), "")
	over := reachEvent("shop", s)
	if over.Data["urgency"] != nil || strings.Contains(over.Body, "your app may be down") {
		t.Fatalf("outdated consequence: %+v", over)
	}
	if !over.Resolve || over.DedupKey != e.DedupKey || over.Type != "incident_resolved" {
		t.Fatal(over)
	}
}

func TestReachFailureMetricCannotExposeCause(t *testing.T) {
	inst := healthInstance("shop", fleet.InstanceStatus{Connected: true, Reach: reach.Status{
		Failures: 17, Cause: reach.Password}})
	installHealthFleet(t, "fleet", inst)
	body := scrapeMetrics(t)
	lines := sampleLines(body, "pg_sage_reach_probe_failures_total")
	if len(lines) != 1 || lines[0] != "pg_sage_reach_probe_failures_total{database=\"shop\"} 17" {
		t.Fatal(lines)
	}
}
