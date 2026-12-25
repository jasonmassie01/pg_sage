package collector

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Each subtest owns its samples. Only the collector's publication path shares them.
func TestWALClockStep(t *testing.T) {
	for _, tc := range []struct {
		name          string
		wall, elapsed time.Duration
	}{
		{"forward", 6 * time.Second, 3 * time.Second},
		{"backward", -time.Second, 3 * time.Second},
		{"stalled", 0, 3 * time.Second},
		{"duplicate read", 6 * time.Second, 0},
		{"reversed read", 6 * time.Second, -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, b := walPair(24000000)
			a.System.walReadMark = time.Now()
			b.System.walReadMark = a.System.walReadMark.Add(tc.elapsed)
			b.System.WALReadAt = a.System.WALReadAt.Add(tc.wall)
			iv := IntervalBetween(a, b)
			if iv == nil {
				t.Fatal("missing database interval for ordered snapshots")
			}
			if tc.elapsed <= 0 {
				if iv.WALBytes != nil || iv.WALSeconds != 0 {
					t.Errorf("unordered observations produced a rate: %+v", iv)
				}
				return
			}
			i64(t, "WALBytes", iv.WALBytes, 24000000)
			if iv.WALSeconds != 3 {
				t.Errorf("measured %v seconds for 3s of steady traffic", iv.WALSeconds)
			}
		})
	}
}

func TestWALClockMixedSnapshots(t *testing.T) {
	for _, firstLive := range []bool{true, false} {
		a, b := walPair(17)
		live := a
		if !firstLive {
			live = b
		}
		live.System.walReadMark = time.Now()
		iv := IntervalBetween(a, b)
		if iv == nil || iv.WALSeconds != 59.5 {
			t.Fatalf("one live mark (first=%v), expected UTC fallback, got %+v", firstLive, iv)
		}
		i64(t, "WALBytes", iv.WALBytes, 17)
	}
}

func TestWALClockLiveAndRestored(t *testing.T) {
	_, c := sysIntervalCollector(t)
	first := collectAndPublish(t, c)
	second := collectAndPublish(t, c)
	s := second.System
	if s.walReadMark == s.walReadMark.Round(0) || s.walReadMark.UTC() != s.WALReadAt {
		t.Fatalf("expected a monotonic midpoint and UTC timestamp, got %v, %v",
			s.walReadMark, s.WALReadAt)
	}
	want := s.walReadMark.Sub(first.System.walReadMark).Seconds()
	if want <= 0 || s.Interval == nil || s.Interval.WALSeconds != want {
		t.Fatalf("published WAL interval = %+v, want %v s", s.Interval, want)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var restored SystemStats
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if !restored.walReadMark.IsZero() || restored.WALReadAt != s.WALReadAt ||
		restored.WALLSN != s.WALLSN || restored.WALLSN <= 0 {
		t.Errorf("restored WAL position %d at %v with mark %v", restored.WALLSN,
			restored.WALReadAt, restored.walReadMark)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var missing SystemStats
	c.readWALPosition(ctx, &missing)
	if !missing.walReadMark.IsZero() || !missing.WALReadAt.IsZero() || missing.WALLSN != 0 {
		t.Error("canceled read published a WAL sample")
	}
}
