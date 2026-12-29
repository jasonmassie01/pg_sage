package notify

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The DB, channel, queue and receiving HTTP handler are real. Only the
// clock and the failed read in the last control are supplied by the test.
func TestChannelReminderWindows(t *testing.T) {
	for _, tc := range []struct {
		name, start, end, zone, severity string
		global                           bool
		delay, held                      time.Duration
	}{
		{"recipient", "22:00", "07:00", "UTC", "warning", false, time.Hour, 9 * time.Hour},
		{"Chicago", "16:00", "17:00", "America/Chicago", "warning", false, time.Hour, time.Hour},
		{"replace", "02:00", "03:00", "UTC", "warning", true, time.Hour, 0},
		{"inherit", "", "", "", "warning", true, time.Hour, 9 * time.Hour},
		{"urgent", "22:00", "07:00", "UTC", "critical", false, 4 * time.Hour, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, seq := newOutboxDB(t, 200)
			d := o.dispatcher(t)
			if tc.global {
				d.SetAlertPolicy(testPolicy(t, "22:00", "07:00"))
			}
			beginRecipient(t, o, d, tc.severity)
			setRecipientWindow(t, o, tc.start, tc.end, tc.zone)
			o.clock.Advance(tc.delay)
			expectRecipientReminder(t, d, o, seq, tc.held)
		})
	}
}

func setRecipientWindow(t *testing.T, o *outboxDB, start, end, zone string) {
	t.Helper()
	tag, err := o.pool.Exec(t.Context(), `UPDATE sage.notification_channels
        SET quiet_start = NULLIF($2,''), quiet_end = NULLIF($3,''), quiet_tz = NULLIF($4,'')
        WHERE id = $1`, o.ch, start, end, zone)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change channel hours: %s %v", tag, err)
	}
}

func beginRecipient(t *testing.T, o *outboxDB, d *Dispatcher, severity string) {
	t.Helper()
	o.clock.now = time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
	got, err := d.Submit(t.Context(), findingEvt(severity))
	if err != nil || got.Enqueued != 1 {
		t.Fatalf("expected one initial alert: %+v %v", got, err)
	}
	checkQuietDrain(t, d, 1)
}

func expectRecipientReminder(t *testing.T, d *Dispatcher, o *outboxDB, seq *statusSeq,
	held time.Duration) {
	t.Helper()
	n, err := d.queueReminders(t.Context(), o.clock.Now())
	if err != nil || n != 1 {
		t.Fatalf("expected one scheduled repeat: %d %v", n, err)
	}
	if held > 0 {
		checkQuietDrain(t, d, 0)
		o.clock.Advance(held - time.Second)
		checkQuietDrain(t, d, 0)
		if hits, ok := seq.counts(); hits != 1 || ok != 1 {
			t.Fatalf("receiver interrupted early: %d/%d", hits, ok)
		}
		o.clock.Advance(time.Second)
	}
	checkQuietDrain(t, d, 1)
	checkQuietDrain(t, d, 0)
	if hits, ok := seq.counts(); hits != 2 || ok != 2 {
		t.Errorf("expected one alert and one reminder: %d/%d", hits, ok)
	}
}

type unavailableRecipient struct{ RuleStore }

func (unavailableRecipient) Channel(context.Context, int) (*Channel, error) {
	return nil, errors.New("recipient unavailable for this read")
}

func TestChannelReminderRetry(t *testing.T) {
	o, seq := newOutboxDB(t, 200)
	d := o.dispatcher(t)
	beginRecipient(t, o, d, "warning")
	setRecipientWindow(t, o, "22:00", "07:00", "UTC")
	o.clock.Advance(time.Hour)
	d.store = unavailableRecipient{d.store}
	if n, err := d.queueReminders(t.Context(), o.clock.Now()); err != nil || n != 0 {
		t.Fatalf("do not guess recipient policy on a failed read: %d %v", n, err)
	}
	expectRecipientReminder(t, o.dispatcher(t), o, seq, 9*time.Hour)
}

func TestChannelReminderConcurrent(t *testing.T) {
	o, seq := newOutboxDB(t, 200)
	d := o.dispatcher(t)
	beginRecipient(t, o, d, "warning")
	setRecipientWindow(t, o, "22:00", "07:00", "UTC")
	o.clock.Advance(time.Hour)
	ctx := t.Context()
	type observation struct {
		n   int
		err error
	}
	out := make(chan observation, 2)
	for _, worker := range []*Dispatcher{d, o.dispatcher(t)} {
		go func() {
			n, err := worker.queueReminders(ctx, o.clock.Now())
			out <- observation{n, err}
		}()
	}
	a, b := <-out, <-out
	if a.n+b.n != 1 || a.err != nil || b.err != nil {
		t.Fatalf("competing reminders: %+v %+v", a, b)
	}
	checkQuietDrain(t, d, 0)
	o.clock.Advance(9 * time.Hour)
	checkQuietDrain(t, d, 1)
	if hits, ok := seq.counts(); hits != 2 || ok != 2 {
		t.Errorf("expected two receipts: %d/%d", hits, ok)
	}
}
