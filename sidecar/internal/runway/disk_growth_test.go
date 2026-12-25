package runway

import (
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/urgency"
)

func TestDiskGrowthProtection(t *testing.T) {
	t.Parallel()
	const gb = 1 << 30
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var rows []diskPoint
	for i := 0; i <= 24; i++ {
		rows = append(rows, diskPoint{now.Add(time.Duration(i-24) * time.Hour), 39 * gb, gb})
	}
	c := DiskCapacity{Bytes: 100 * gb}
	r := diskReading(rows, c, 16*gb)
	if !r.known || r.issue != nil {
		t.Fatalf("flat: %+v", r)
	}
	with := func(amt float64) {
		rows = append(rows, diskPoint{rows[len(rows)-1].at.Add(15 * time.Minute), amt, gb})
	}
	with(44 * gb)
	r = diskReading(rows, c, 16*gb)
	if r.issue != nil && r.issue.Severity == SeverityCritical {
		t.Fatalf("one jump: %+v", r.issue)
	}
	rows = rows[:25]
	for i := 1; i <= 3; i++ {
		with((39 + float64(i)*.83) * gb)
		r = diskReading(rows, c, 16*gb)
		urgent := r.issue != nil && r.issue.Detail["urgency"] == string(urgency.Now)
		if urgent != (i == 3) {
			t.Errorf("growth %d: %+v", i, r.issue)
		}
	}
	with(41.49 * gb)
	with(41.49 * gb)
	if r = diskReading(rows, c, 16*gb); r.issue != nil && r.issue.Severity == SeverityCritical {
		t.Fatalf("stale surge: %+v", r.issue)
	}
	rows = append(rows, diskPoint{rows[len(rows)-1].at.Add(time.Minute), 10 * gb, gb})
	if d := diskReading(rows, c, 16*gb); d.known || d.issue != nil {
		t.Fatalf("fall: %+v", d)
	}
}

func TestDiskUnknownAndLow(t *testing.T) {
	const gb = 1 << 30
	x := []diskPoint{{time.Unix(10000, 0), 19.1 * gb, math.NaN()}}
	if d := diskReading(x, DiskCapacity{}, 16*gb); d.known || d.issue != nil {
		t.Fatalf("unknown: %+v", d)
	}
	if d := diskReading(x, DiskCapacity{Bytes: 20 * gb}, 16*gb); d.issue == nil ||
		d.issue.Severity != SeverityWarning || d.issue.Detail["minimum_usage"] != true {
		t.Fatalf("low: %+v", d)
	}
	x[0].db = 20 * gb
	if d := diskReading(x, DiskCapacity{Bytes: 20 * gb}, 16*gb); d.issue == nil ||
		d.issue.Severity != SeverityCritical {
		t.Fatalf("full: %+v", d)
	}
	x[0].wal = 8 * gb
	if x[0].growth(16*gb) != 20*gb {
		t.Fatal("normal WAL counted")
	}
	x[0].wal = 24 * gb
	if x[0].growth(16*gb) != 28*gb {
		t.Fatal("retained WAL missed")
	}
}
