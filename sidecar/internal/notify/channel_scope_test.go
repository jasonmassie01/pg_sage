package notify

import (
	"strings"
	"testing"
)

func TestChannelScopeBeforeQueueAndAgainBeforeDelivery(t *testing.T) {
	rig := newClassRig(t, 0)
	rig.store.mu.Lock()
	ch := rig.store.channels[rig.ch]
	ch.Databases = []string{"orders"}
	rig.store.channels[rig.ch] = ch
	rig.store.mu.Unlock()
	e := criticalEvent()
	e.Data["database"] = "pay"
	if got := rig.submit(t, e); got.Enqueued != 0 {
		t.Fatal("foreign database routed")
	}
	if got := rig.submit(t, criticalEvent()); got.Enqueued != 1 {
		t.Fatal("local event was lost")
	}
	rig.store.mu.Lock()
	ch.Databases = []string{"pay"}
	rig.store.channels[rig.ch] = ch
	rig.store.mu.Unlock()
	rig.drain(t)
	if len(rig.subjects()) != 0 {
		t.Fatal("channel changed, pending delivery still leaked")
	}
}

func TestScopedChannelWillNotReceiveAnUnfilteredRollup(t *testing.T) {
	ch := Channel{Databases: []string{"orders"}}
	e := Event{Type: EventDigestReady, Subject: "all databases", Body: "pay leaked",
		Data: map[string]any{"database": "all", "weekly_parts": map[string]any{"pay": "bank", "orders": "orders status"}}}
	scoped, ok := channelEvent(ch, e)
	if !ok || strings.Contains(scoped.Body, "pay") || !strings.Contains(scoped.Body, "orders status") ||
		scoped.Data["weekly_parts"] != nil || scoped.Data["database"] != "orders" {
		t.Fatalf("bad scope %+v", scoped)
	}
	if !strings.Contains(e.Body, "pay") || e.Data["weekly_parts"] == nil {
		t.Fatal("modified shared event")
	}
	for _, db := range []string{"", "all", "pay", "Orders"} {
		if _, ok := channelEvent(ch, Event{Data: map[string]any{"database": db}}); ok {
			t.Errorf("accepted scope %q", db)
		}
	}
}
