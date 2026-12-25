package notify

import "testing"

// Empty channel configurations and the in-memory mock sender leave no route
// to a provider. Read the database delivery log, not only dispatcher counters.
func TestDigestDecisionClassRuleIsAuthoritative(t *testing.T) {
	for _, name := range []string{"selected", "disabled", "higher severity"} {
		t.Run(name, func(t *testing.T) {
			p := defaultRuleDB(t)
			insertTestChannel(t, p, "other", "webhook", nil, true)
			owner := insertTestChannel(t, p, "chosen", "webhook", nil, true)
			threshold := "info"
			if name == "higher severity" {
				threshold = "warning"
			}
			_, err := p.Exec(t.Context(), `INSERT INTO sage.notification_rules
				(channel_id,event,delivery_class,enabled,min_severity)
				VALUES ($1,'class:digest','digest',$2,$3)`, owner, name != "disabled", threshold)
			if err != nil {
				t.Fatal(err)
			}
			store := NewPoolStore(p, nil)
			added, err := store.EnsureDefaultRule(t.Context(), EventDigestReady)
			if err != nil || added || len(digestRules(t, p)) != 0 {
				t.Errorf("existing %s rule gained a fallback destination: %t %v", name, added, err)
			}
			d := NewDispatcherWithStore(store, func(string, string, ...any) {})
			d.RegisterSender(newMockSender("webhook"))
			res, receipts, err := d.SubmitWithOutcomes(t.Context(), digestEvent())
			want := 0
			if name == "selected" {
				want = 1
			}
			if err != nil || res.Delivered != want || len(receipts) != want ||
				(want > 0 && receipts[0].ChannelID != owner) {
				t.Errorf("wanted %d authorized destinations, got %+v err=%v", want, receipts, err)
			}
			var other int
			err = p.QueryRow(t.Context(), `SELECT count(*) FROM sage.notification_log
				WHERE channel_id <> $1`, owner).Scan(&other)
			if err != nil || other != 0 {
				t.Fatalf("unexpected recipients in the delivery log: %d err=%v", other, err)
			}
		})
	}
}

func TestDigestDecisionNoTicketFallback(t *testing.T) {
	p := defaultRuleDB(t)
	insertTestChannel(t, p, "tickets", "jira", nil, true)
	insertTestChannel(t, p, "pager", "pagerduty", nil, true)
	store := NewPoolStore(p, nil)
	if added, err := store.EnsureDefaultRule(t.Context(), EventDigestReady); err != nil ||
		added || len(digestRules(t, p)) > 0 {
		t.Fatalf("ticketing or pager became a destination, added=%t err=%v", added, err)
	}
}
