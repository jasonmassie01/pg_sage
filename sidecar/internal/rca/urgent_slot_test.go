package rca

import (
	"strings"
	"testing"
	"time"
)

// One watch per serial poller. Independent recovery and persistence use real
// fixture databases in TestOnCallIndependentRecoveries and the hosted pair.
func TestUrgentSlotAvailability(t *testing.T) {
	t.Parallel()
	now := time.Unix(1900000000, 0)
	for _, tc := range []struct {
		state       string
		bytes       int64
		active      bool
		want, avoid string
	}{
		{"lost", -1, false, "resync", "MiB"},
		{"lost", 0, false, "lost", "retains"},
		{"unreserved", 38 << 30, false, "38912 MiB", "lost"},
		{"unreserved", 200, false, "at risk", "lost"},
		{"unreserved", -1, true, "at risk", "MiB"},
		{"", 2 << 30, false, "", ""},
		{"reserved", 2 << 30, true, "", ""},
		{"unrecognized", 99 << 30, false, "", ""},
	} {
		var w BacklogWatch
		r := backlogSample{slot: "orders", status: tc.state, retained: tc.bytes, active: tc.active}
		_, m := w.observe(r, now)
		if tc.want == "" {
			if m.Known || m.Active {
				t.Errorf("unconfirmed observation: %+v", m)
			}
			continue
		}
		if !m.Known || !m.Active || !strings.Contains(m.Title, tc.want) ||
			strings.Contains(m.Title, tc.avoid) || !strings.Contains(m.Title, "orders") {
			t.Errorf("%+v: wrong slot diagnosis %+v", tc, m)
		}
	}
}

func TestUrgentSlotActiveApply(t *testing.T) {
	t.Parallel()
	start := time.Unix(1900000000, 0)
	row := backlogSample{slot: "orders", status: "reserved", retained: 1 << 30,
		position: "0/B", active: true}
	var w BacklogWatch
	for i := 0; i < 5; i++ {
		row.retained += 1 << 25
		_, m := w.observe(row, start.Add(time.Duration(i)*15*time.Second))
		if m.Active || m.Known {
			t.Fatalf("flat active reader at poll %d is inconclusive: %+v", i, m)
		}
	}
	row.active = false
	row.retained += 1 << 22
	if _, m := w.observe(row, start.Add(75*time.Second)); m.Active || m.Known {
		t.Fatalf("one reading since disconnect: %+v", m)
	}
	row.retained += 1 << 22
	_, m := w.observe(row, start.Add(90*time.Second))
	if !m.Active || !m.Known || !strings.Contains(m.Title, "inactive") {
		t.Fatalf("inactive stall missed: %+v", m)
	}
	row.active = true
	row.position = "0/C"
	_, m = w.observe(row, start.Add(105*time.Second))
	if m.Active || !m.Known {
		t.Fatalf("confirmed progress missed: %+v", m)
	}
}
