package store

import (
	"context"
	"github.com/pg-sage/sidecar/internal/notify"
	"testing"
)

type reachableSender struct{ f func() }

func (reachableSender) Type() string { return "slack" }
func (s reachableSender) Send(context.Context, notify.Channel, notify.Event) error {
	if s.f != nil {
		s.f()
	}
	return nil
}

func TestChannelTestReceiptStaysAtTheTestedDestination(t *testing.T) {
	pool, ctx := coverageDB(t)
	d := notify.NewDispatcher(pool, func(string, string, ...any) {})
	d.RegisterSender(reachableSender{})
	ns := NewNotificationStore(pool, d)
	id := createRegressionChannel(t, ns, ctx, "receipt")
	check := func(want bool) {
		var ok bool
		err := pool.QueryRow(ctx, `SELECT test_passed_at IS NOT NULL FROM sage.notification_channels
  WHERE id=$1`, id).Scan(&ok)
		if err != nil || ok != want {
			t.Fatalf("receipt %v want %v err %v", ok, want, err)
		}
	}
	check(false)
	if err := ns.TestChannel(ctx, id); err != nil {
		t.Fatal(err)
	}
	check(true)
	change := func(part string) {
		err := ns.UpdateChannel(ctx, id, "receipt-"+part,
			map[string]string{"webhook_url": "https://hooks.slack.com/services/T/B/" + part}, true)
		if err != nil {
			t.Fatal(err)
		}
	}
	change("edited")
	check(false)
	d.RegisterSender(reachableSender{func() { change("concurrent") }})
	if err := ns.TestChannel(ctx, id); err == nil {
		t.Fatal("new address was credited with the old test")
	}
	check(false)
}
