package notify

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// No concurrency needed here. MemoryStore and the sender recorder are isolated
// per test. Real default-rule and leader races exercise the database path.
type missingDigestRoute struct{ *MemoryStore }

func (missingDigestRoute) ClassRules(context.Context, Class) ([]Rule, error) {
	return nil, errors.New("digest routing table unavailable")
}

func TestDigestDecisionClassReadFailure(t *testing.T) {
	store := missingDigestRoute{NewMemoryStore()}
	d := NewDispatcherWithStore(store, func(string, string, ...any) {})
	sink := newMockSender("webhook")
	d.RegisterSender(sink)
	res, receipts, err := d.SubmitWithOutcomes(t.Context(), digestEvent())
	if err == nil || !strings.Contains(err.Error(), "routing table") ||
		len(receipts) != 0 || res.Delivered != 0 || sink.callCount() != 0 {
		t.Fatalf("read failure looks like a deliberate opt-out: %+v %v", res, err)
	}
	id := store.AddChannel(Channel{Name: "dedicated", Type: "webhook", Enabled: true})
	store.AddRule(Rule{ChannelID: id, Event: EventDigestReady, MinSeverity: "info", Enabled: true})
	res, receipts, err = d.SubmitWithOutcomes(t.Context(), digestEvent())
	if err != nil || res.Delivered != 1 || len(receipts) != 1 || sink.callCount() != 1 ||
		receipts[0].ChannelID != id || receipts[0].Status != OutcomeSent {
		t.Fatalf("lost explicit rule during a failed class lookup: %+v %v", receipts, err)
	}
}
