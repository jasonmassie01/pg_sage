package notify

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAlertTimeDeliveryAndTestDestination(t *testing.T) {
	at := time.Date(2026, 12, 22, 4, 25, 0, 0, time.UTC)
	d := NewDispatcherWithStore(nil, nil)
	d.now = func() time.Time { return at }
	policy, _ := NewAlertPolicy(0, nil, "", "", "America/Chicago")
	d.SetAlertPolicy(policy)
	e := Event{Type: "test", Body: "Try this", Data: map[string]any{"database": "orders"}}
	for _, kind := range []string{"email", "telegram", "teams"} {
		c := Channel{Type: kind}
		if got := d.forDelivery(c, e); !strings.HasSuffix(got.Body, "Sent 21 Dec 22:25 CST") {
			t.Errorf("missing install zone in %s %q", kind, got.Body)
		}
		s := newMockSender(kind)
		d.RegisterSender(s)
		c.QuietTZ = "America/New_York"
		if err := d.TestDestination(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		if len(s.calls) != 1 || !strings.HasSuffix(s.calls[0].Event.Body, "Sent 21 Dec 23:25 EST") {
			t.Errorf("no channel override for %s %+v", kind, s.calls)
		}
	}
	pager := d.forDelivery(Channel{Type: "pagerduty"}, e)
	if pager.Data["sent_at_display"] != "21 Dec 22:25 CST" || len(e.Data) != 1 {
		t.Fatal("missing pager time or mutated shared data")
	}
	if out := d.forDelivery(Channel{Type: "webhook"}, e); out.Body != "Try this" || len(out.Data) != 1 {
		t.Errorf("webhook was rewritten: %+v", out)
	}
	at = time.Date(2027, 3, 14, 8, 0, 0, 0, time.UTC)
	if got := d.forDelivery(Channel{Type: "email"}, e); !strings.HasSuffix(got.Body, "14 Mar 03:00 CDT") {
		t.Errorf("daylight savings: %+v", got)
	}
}

func TestSlackDateTagOnlyInContext(t *testing.T) {
	at := time.Date(2026, 12, 22, 4, 25, 0, 0, time.UTC)
	d := Dispatcher{now: func() time.Time { return at }}
	evt := d.forDelivery(Channel{Type: "slack"}, Event{Subject: "Use this", Body: "<!date^1>"})
	data, err := buildSlackPayload(evt)
	if err != nil {
		t.Fatal(err)
	}
	var msg struct {
		Blocks []struct {
			Text     struct{ Text string }
			Elements []struct{ Text string }
		}
	}
	if err := json.Unmarshal(data, &msg); err != nil || len(msg.Blocks) != 3 || len(msg.Blocks[2].Elements) != 1 {
		t.Fatalf("slack structure %s %v", data, err)
	}
	want := fmt.Sprintf("<!date^%d^{date_short_pretty} {time}|22 Dec 2026 04:25 UTC>", at.Unix())
	if !strings.HasSuffix(msg.Blocks[2].Elements[0].Text, want) ||
		strings.Contains(msg.Blocks[1].Text.Text, "<!date") {
		t.Errorf("missing date tag or unescaped event data: %s", data)
	}
}
