package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestIncidentSubmitReturnsPartialOutcome(t *testing.T) {
	store := NewMemoryStore()
	store.FailSchedule = errors.New("fixture outbox unavailable")
	d := NewDispatcherWithStore(store, func(string, string, ...any) {})
	d.UseOutbox(store)
	d.RegisterSender(newMockSender("webhook"))
	id := store.AddChannel(Channel{Name: "ops", Type: "webhook", Enabled: true})
	store.AddRule(Rule{ChannelID: id, Event: "incident_detected", Enabled: true, MinSeverity: "info"})
	ev := IncidentDetectedEvent(IncidentInfo{ID: "i1", Database: "orders", Severity: "critical"})
	res, outcomes, err := d.SubmitWithOutcomes(t.Context(), ev)
	if err == nil || res.Refused != 1 || len(outcomes) != 1 ||
		outcomes[0].Status != OutcomeRefused || outcomes[0].ChannelID != id {
		t.Fatalf("outbox failure masked: %+v, %+v, %v", res, outcomes, err)
	}
	ev.SkipChannels = map[int]bool{id: true}
	res, outcomes, err = d.SubmitWithOutcomes(t.Context(), ev)
	if err != nil || res != (DispatchResult{}) || len(outcomes) != 0 {
		t.Fatalf("retried completed delivery: %+v, %+v, %v", res, outcomes, err)
	}
	raw, err := json.Marshal(ev)
	if err != nil || bytes.Contains(raw, []byte("SkipChannels")) {
		t.Fatalf("retry metadata leaked in event: %s, %v", raw, err)
	}
	stored, err := encodeEvent(ev)
	if err != nil || strings.Contains(string(stored), "SkipChannels") {
		t.Fatalf("retry metadata in outbox: %s, %v", stored, err)
	}
}

func TestIncidentSubmitRefusesUnavailableClassRoutes(t *testing.T) {
	s := missingDigestRoute{NewMemoryStore()}
	d := NewDispatcherWithStore(s, func(string, string, ...any) {})
	for _, kind := range []string{"incident_detected", "incident_escalated"} {
		ev := Event{Type: kind, Severity: "critical"}
		_, outcomes, err := d.SubmitWithOutcomes(t.Context(), ev)
		if err == nil || !strings.Contains(err.Error(), "routing table") || len(outcomes) > 0 {
			t.Errorf("class read failure for %s: %+v, %v", kind, outcomes, err)
		}
	}
}
