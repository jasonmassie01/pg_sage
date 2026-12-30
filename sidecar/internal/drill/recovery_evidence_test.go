package drill

import (
	"strings"
	"testing"
	"time"
)

// Only values are passed to these functions. Parallel trials also check for shared state.
func TestRecoveryEvidenceLineage(t *testing.T) {
	source := restoreOrigin{system: 40, database: 9, name: "orders"}
	for _, tc := range []struct {
		name string
		out  restoreOrigin
		want string
	}{
		{"physical", source, StatusPass},
		{"sibling", restoreOrigin{40, 10, "payments"}, StatusFail},
		{"replacement", restoreOrigin{40, 10, "orders"}, StatusFail},
		{"renamed", restoreOrigin{40, 9, "old"}, StatusFail},
		{"unrelated", restoreOrigin{41, 9, "orders"}, StatusUnknown},
		{"absent", restoreOrigin{}, StatusUnknown},
		{"empty", restoreOrigin{40, 9, ""}, StatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := restoredDatabase(source, tc.out)
			if got.Name != "database" || got.Status != tc.want || got.Evidence == "" {
				t.Fatalf("got %+v, want %s with evidence", got, tc.want)
			}
			if tc.want == StatusFail && !strings.Contains(got.Evidence, "database") {
				t.Fatalf("failure does not explain the database discrepancy: %q", got.Evidence)
			}
			if reverse := restoredDatabase(tc.out, source); reverse.Status != tc.want {
				t.Fatalf("reversed inputs: %+v, want %s", reverse, tc.want)
			}
		})
	}
}

func TestRecoveryEvidencePolicy(t *testing.T) {
	start := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		age, max time.Duration
		want     string
	}{
		{"exact", time.Hour, time.Hour, StatusPass},
		{"beyond", time.Hour + time.Microsecond, time.Hour, StatusFail},
		{"invalid", time.Minute, -time.Second, StatusFail},
		{"default", 26 * time.Hour, 0, StatusPass},
		{"override", 48 * time.Hour, 72 * time.Hour, StatusPass},
		{"ready", -time.Minute, time.Hour, StatusPass},
		{"ahead", -time.Minute - time.Microsecond, time.Hour, StatusFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := backupAge(start, start.Add(time.Minute), start.Add(-tc.age), tc.max)
			if got.Name != "backup_age" || got.Status != tc.want || got.Evidence == "" {
				t.Fatalf("got %+v, want %s", got, tc.want)
			}
		})
	}
}

func TestRecoveryEvidenceClocks(t *testing.T) {
	now := time.Now()
	for _, times := range [][3]time.Time{
		{}, {{}, now, now}, {now, {}, now}, {now, now, {}},
		{now, now.Add(-time.Minute), now.Add(-time.Hour)},
	} {
		got := backupAge(times[0], times[1], times[2], 0)
		if got.Status != StatusFail || got.Evidence == "" {
			t.Fatalf("invalid times yielded %+v", got)
		}
	}
}

func TestRecoveryEvidenceLimitOverride(t *testing.T) {
	r := newRig(t, fixtureSQL, true, time.Second)
	d := r.drill(t, "owner-limit")
	d.Now = func() time.Time { return r.recoveryPoint.Add(2 * time.Hour) }
	d.Invariants.MaxBackupAge = time.Hour
	res, err := d.Run(t.Context())
	if err != nil || res.Passed || !strings.Contains(res.Failure, "backup_age") ||
		onlyRow(t, r.control).passed {
		t.Fatalf("ignored owner limit, pass=%v err=%v reason=%q", res.Passed, err, res.Failure)
	}
}

func TestRecoveryEvidenceMarkerAfterPoint(t *testing.T) {
	r := newRig(t, fixtureSQL, true, -time.Hour)
	res, err := r.drill(t, "marker-order").Run(t.Context())
	if err != nil || res.Passed || res.RPOSeconds != nil || res.RPOReason == "" ||
		!strings.Contains(res.Failure, "marker") || onlyRow(t, r.control).passed {
		t.Fatalf("invalid marker yielded pass=%v, err=%v, reason=%q", res.Passed, err, res.Failure)
	}
}
