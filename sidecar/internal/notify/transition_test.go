package notify

import (
	"strings"
	"testing"
)

func TestWarningIncidentClosesOnTheOriginalChannelAfterRuleRemoval(t *testing.T) {
	rig := newClassRig(t, 0)
	info := IncidentInfo{ID: "i1", Database: "orders", Severity: "warning", RootCause: "waiting"}
	if got := rig.submit(t, IncidentDetectedEvent(info)); got.Enqueued != 1 {
		t.Fatal(got)
	}
	rig.drain(t)
	rig.store.mu.Lock()
	rig.store.rules = nil
	rig.store.mu.Unlock()
	if got := rig.submit(t, IncidentResolvedEvent(info)); got.Enqueued != 1 {
		t.Fatal(got)
	}
	rig.drain(t)
	got := rig.store.Deliveries()
	if len(got) != 2 || got[0].Event.Resolve || !got[1].Event.Resolve ||
		got[0].Event.DedupKey != got[1].Event.DedupKey || got[0].ChannelID != got[1].ChannelID {
		t.Fatalf("incident transitions: %+v", got)
	}
	if got := rig.submit(t, IncidentResolvedEvent(info)); got.Enqueued != 0 {
		t.Fatal("duplicate closure")
	}
}

func TestFindingAlertRoutesLegacyKindsOnceAndCoalescesAFailedOpen(t *testing.T) {
	rig := newClassRig(t, 0, 500, 200)
	for _, event := range []string{"finding_critical", "finding_opened"} {
		rig.store.AddRule(Rule{ChannelID: rig.ch, Event: event, MinSeverity: "info", Enabled: true})
	}
	e := FindingOpenedEvent("Space is low", "detail", "orders", "space", "db", "critical")
	if v := rig.submit(t, e); v.Enqueued != 1 {
		t.Fatal(v)
	}
	rig.drain(t)
	if v := rig.submit(t, FindingResolvedEvent("Space is low", "orders", "space", "db", "critical")); v.Enqueued != 1 {
		t.Fatal(v)
	}
	rig.drain(t)
	rows := rig.store.Deliveries()
	if len(rows) != 2 || rows[1].Status != "sent" || !strings.Contains(rows[1].Event.Body, "before") {
		t.Fatalf("sent a standalone resolution or an outdated trigger: %+v", rows)
	}
}

func TestOpenAlertCannotBeLeakedToANewlyAddedChannel(t *testing.T) {
	rig := newClassRig(t, 0)
	c := FindingResolvedEvent("Space is low", "orders", "space", "db", "critical")
	if got := rig.submit(t, c); got.Enqueued != 0 {
		t.Fatalf("orphan %+v", got)
	}
	if len(rig.store.Outbox()) != 0 {
		t.Fatal("unexpected entry")
	}
}

func TestClosedLegacyPageIsNotBroadcastOnRuleChange(t *testing.T) {
	rig := newClassRig(t, 0)
	e := ResolvedEvent(FindingCriticalEvent("Bloat", "x", "orders", "bloat", "t"))
	rig.store.AddRule(Rule{ChannelID: rig.ch, Event: e.Type, Enabled: true, MinSeverity: "info"})
	if res := rig.submit(t, e); res.Enqueued != 1 {
		t.Fatalf("expected one close for a pre-state page, got %+v", res)
	}
	rig.drain(t)
	other := rig.store.AddChannel(Channel{Name: "other", Type: "webhook", Enabled: true})
	rig.store.AddRule(Rule{ChannelID: other, Event: e.Type, Enabled: true, MinSeverity: "info"})
	if res := rig.submit(t, e); res.Enqueued != 0 || res.Refused != 0 || res.Delivered != 0 {
		t.Fatalf("closed history lost during a rule change: %+v", res)
	}
	rig.drain(t)
	if rows := rig.store.Deliveries(); len(rows) != 1 || rows[0].ChannelID != rig.ch {
		t.Fatalf("unexpected deliveries: %+v", rows)
	}
}

func TestDistinctRoutesPrefersAnEligibleRuleAndPreservesFilterDiagnostics(t *testing.T) {
	if got := distinctRoutes(nil, "warning"); len(got) != 0 {
		t.Fatal(got)
	}
	rs := []Rule{
		{ID: 21, ChannelID: 1, MinSeverity: "critical"},
		{ID: 22, ChannelID: 2, MinSeverity: "critical"},
		{ID: 23, ChannelID: 1, MinSeverity: "warning"},
		{ID: 24, ChannelID: 1, MinSeverity: "info"},
	}
	got := distinctRoutes(rs, "warning")
	if len(got) != 2 || got[0].ID != 23 || got[1].ID != 22 {
		t.Fatalf("wanted one eligible and one filtered route: %+v", got)
	}
}
