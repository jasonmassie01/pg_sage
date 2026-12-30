package drill

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The scheduler serializes drills for one database. These tests share the package's
// scratch history, so the concurrent scheduler checks stay in scheduler_test.go.
func TestRecoveryEvidenceAge(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		pass bool
	}{
		{"fresh", 0, true},
		{"limit", 26 * time.Hour, true},
		{"over", 26*time.Hour + time.Microsecond, false},
		{"old", 2 * 24 * time.Hour, false},
		{"future", -time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, fixtureSQL, true, 3*time.Second)
			d := r.drill(t, "age-"+tc.name)
			d.Now = func() time.Time { return r.recoveryPoint.Add(tc.age) }
			res, err := d.Run(t.Context())
			if err != nil || res.Passed != tc.pass || onlyRow(t, r.control).passed != tc.pass {
				t.Fatalf("age %v, passed %v, want %v, error %v", tc.age, res.Passed, tc.pass, err)
			}
			want := StatusFail
			if tc.pass {
				want = StatusPass
			}
			if got := statusesOf(res.Invariants, "backup_age")[""]; got != want {
				t.Fatalf("age %v, status %q, want %s", tc.age, got, want)
			}
			if !tc.pass && (!strings.Contains(res.Failure, "backup_age") ||
				wireSummary(t, res) != "") {
				t.Fatalf("missing age failure or misleading success: %q", res.Failure)
			}
		})
	}
}

func wireSummary(t *testing.T, r Result) string {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var body struct {
		Summary string `json:"recovery_summary"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	return body.Summary
}

func TestRecoveryEvidenceMarker(t *testing.T) {
	for _, marker := range []bool{true, false} {
		r := newRig(t, fixtureSQL, marker, 4*time.Minute)
		d := r.drill(t, "recover-marker")
		d.Now = func() time.Time { return r.recoveryPoint.Add(14 * time.Minute) }
		res, err := d.Run(t.Context())
		if err != nil || !res.Passed || res.ID <= 0 {
			t.Fatalf("marker=%v, passed=%v, id=%d, err=%v", marker, res.Passed, res.ID, err)
		}
		if marker && (res.RPOSeconds == nil || *res.RPOSeconds != 240) {
			t.Fatal("changed the historical marker-to-point interval")
		}
		if !marker && (res.RPOSeconds != nil || res.RPOReason == "") {
			t.Fatal("missing marker reported as zero loss")
		}
		history, err := d.Store.History(t.Context(), res.Database, 1)
		if err != nil || len(history) != 1 || history[0].ID != res.ID {
			t.Fatalf("read result %d: got %d rows, err=%v", res.ID, len(history), err)
		}
		message := wireSummary(t, res)
		if message == "" || wireSummary(t, history[0]) != message ||
			!strings.Contains(message, "marker") {
			t.Fatal("missing explanation or stored explanation changed")
		}
		if marker && !strings.Contains(message, "18 min") ||
			!marker && !strings.Contains(message, "unknown") {
			t.Fatalf("marker=%v, unexpected summary %q", marker, message)
		}
	}
}

func TestRecoveryEvidenceMissingPoint(t *testing.T) {
	r := newRig(t, fixtureSQL, true, 90*time.Second)
	r.adapter.from = time.Time{}
	res, err := r.drill(t, "missing-point").Run(t.Context())
	if err != nil || res.Passed || !res.RecoveryPoint.IsZero() || res.RPOSeconds != nil ||
		!strings.Contains(res.Failure, "backup_age") {
		t.Fatalf("missing point became %v, pass=%v, err=%v", res.RecoveryPoint, res.Passed, err)
	}
	entry := onlyRow(t, r.control)
	if entry.passed || entry.rpo != nil || !strings.Contains(entry.failure, "backup_age") {
		t.Fatal("stored a recovery claim without a recovery point")
	}
}

func TestRecoveryEvidenceWriteError(t *testing.T) {
	r := newRig(t, fixtureSQL, true, time.Minute)
	d := r.drill(t, "history-write")
	closed, err := pgxpool.NewWithConfig(t.Context(), r.control.Config())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	d.Store = NewStore(closed)
	res, err := d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "record restore drill") ||
		res.Passed || res.ID != 0 || !strings.Contains(res.Failure, "record") ||
		wireSummary(t, res) != "" {
		t.Fatalf("unrecorded result passed=%v, id=%d, err=%v", res.Passed, res.ID, err)
	}
	if made, destroyed := r.adapter.counts(); made != 1 || destroyed != 1 {
		t.Fatalf("made %d copies and destroyed %d", made, destroyed)
	}
	if found, err := NewStore(r.control).History(t.Context(), res.Database, 1); err != nil ||
		len(found) != 0 {
		t.Fatalf("unexpected history after failed record, %d rows, err=%v", len(found), err)
	}
}
