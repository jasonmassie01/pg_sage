package notify

import (
	"testing"
	"time"
)

// Values are exact UTC minutes. The desired release is the first instant
// for which the recipient's local hours allow a noncritical delivery.
func TestQuietClockJump(t *testing.T) {
	for _, tc := range []struct{ name, zone, start, end, due, want string }{
		{"missing", "America/Chicago", "22:00", "02:30", "03-08 06:30", "03-08 08:00"},
		{"last", "America/Chicago", "22:00", "02:30", "03-08 07:59", "03-08 08:00"},
		{"exact", "America/Chicago", "22:00", "02:30", "03-08 08:00", "03-08 08:00"},
		{"cross", "America/Chicago", "22:00", "03:30", "03-08 07:50", "03-08 08:30"},
		{"first", "America/Chicago", "22:00", "01:30", "11-01 06:15", "11-01 06:30"},
		{"second", "America/Chicago", "22:00", "01:30", "11-01 07:15", "11-01 07:30"},
		{"fold", "America/Chicago", "01:15", "02:00", "11-01 06:40", "11-01 07:00"},
		{"half", "Australia/Lord_Howe", "22:00", "02:10", "10-03 15:20", "10-03 15:30"},
		{"fixed", "UTC", "22:00", "02:30", "03-08 02:29", "03-08 02:30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := mustQuiet(t, tc.start, tc.end, tc.zone)
			due, end := jumpUTC(t, tc.due), jumpUTC(t, tc.want)
			if got := w.Until(due); !got.Equal(end) || !w.Until(got).Equal(got) {
				t.Errorf("quiet release from %v was %v, want %v", due, got, end)
			}
			if due.Before(end) && !w.Until(end.Add(-time.Nanosecond)).Equal(end) {
				t.Errorf("unexpected release in the last second before %v", end)
			}
		})
	}
}

func jumpUTC(t *testing.T, when string) time.Time {
	t.Helper()
	got, err := time.Parse("2006-01-02 15:04", "2026-"+when)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestQuietClockJumpOutbox(t *testing.T) {
	o, seq := newOutboxDB(t, 200)
	setRecipientWindow(t, o, "22:00", "02:30", "America/Chicago")
	d := o.dispatcher(t)
	o.clock.now = jumpUTC(t, "03-08 06:30")
	res, err := d.Submit(t.Context(), findingEvt("warning"))
	if err != nil || res.Enqueued != 1 {
		t.Fatalf("expected one deferred warning: %+v, %v", res, err)
	}
	o.clock.now = jumpUTC(t, "03-08 07:30")
	checkQuietDrain(t, d, 0)
	o.clock.now = jumpUTC(t, "03-08 07:59").Add(59 * time.Second)
	checkQuietDrain(t, d, 0)
	o.clock.Advance(time.Second)
	checkQuietDrain(t, d, 1)
	checkQuietDrain(t, d, 0)
	if hits, ok := seq.counts(); hits != 1 || ok != 1 {
		t.Errorf("expected one delivery after quiet hours: %d/%d", hits, ok)
	}
}
