package backtest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Production defaults affect which periods can be compared. Assert values
// independently of the constants used when constructing a fixture.
func TestWeeklyReplayDefaults(t *testing.T) {
	cfg := (Config{Database: "reports"}).Defaults()
	if cfg.Days != 90 || cfg.Placebos != 300 || cfg.MaxRuntime != 10*time.Minute ||
		cfg.Cycle != time.Minute || cfg.Now == nil || cfg.Now().IsZero() {
		t.Fatalf("default history, budget or cadence changed: %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	custom := Config{Database: "daily", Days: 28, Placebos: 5, Seed: -5,
		MaxRuntime: time.Second, Cycle: 5 * time.Minute, Now: func() time.Time { return weeklyNow }}
	got := custom.Defaults()
	if got.Database != custom.Database || got.Days != 28 || got.Placebos != 5 || got.Seed != -5 ||
		got.MaxRuntime != time.Second || got.Cycle != 5*time.Minute || !got.Now().Equal(weeklyNow) {
		t.Fatalf("overwrote an explicit replay setting: %+v", got)
	}
	for _, tc := range []struct {
		field string
		edit  func(*Config)
	}{
		{"--database", func(c *Config) { c.Database = "" }},
		{"--days", func(c *Config) { c.Days = -1 }},
		{"--placebos", func(c *Config) { c.Placebos = -1 }},
		{"verify.backtest_max_runtime", func(c *Config) { c.MaxRuntime = -time.Second }},
	} {
		c := custom
		tc.edit(&c)
		if err := c.Defaults().Validate(); err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("invalid override for %s should survive to validation, got %v", tc.field, err)
		}
	}
}

// Drive the real loop until the first message and then cancel it.
// No clock advance, background goroutine or live store needed. Store
// integration and simultaneous work on the same database have separate tests.
func TestWeeklyReplayOperatorMessage(t *testing.T) {
	for _, fail := range []bool{true, false} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			t.Parallel()
			f := &weeklyFake{}
			if fail {
				f.runErr = errors.New("missing observation window")
			}
			w := f.weekly(weeklyNow)
			w.Period = 2 * time.Hour
			if w.period() != 2*time.Hour {
				t.Fatalf("configured cadence ignored: %s", w.period())
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var lines []string
			w.Log = func(component, format string, args ...any) {
				lines = append(lines, component+" "+fmt.Sprintf(format, args...))
				cancel()
			}
			w.Loop(ctx)
			if len(lines) != 1 || len(f.ran) != 1 || !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatalf("unexpected work after cancellation: messages=%q runs=%d", lines, len(f.ran))
			}
			want := "stored: gate passed"
			if fail {
				want = "missing observation window"
			}
			if !strings.HasPrefix(lines[0], "verify verifier back-test") ||
				!strings.Contains(lines[0], want) || !strings.Contains(lines[0], "\"db\"") ||
				fail != w.failedAt.Equal(weeklyNow) {
				t.Fatalf("wrong database, outcome or retry state: %q %v", lines, w.failedAt)
			}
		})
	}
}

// A missing result cannot become a zero-error pass. Keep the original
// denominator, uncertainty and comparison visible on a partial report.
func TestWeeklyReplayTable(t *testing.T) {
	if got := strings.Count(FixtureTable(nil), "\n"); got != 2 {
		t.Fatalf("empty report has %d lines, expected only the header", got)
	}
	counts := Counts{Placebos: 310, Excluded: 10, Inconclusive: 77, Injected: 300, Detected: 223}
	entries := map[string]Result{
		FixtureWeeklyOnly:   {V2: counts, V1: passing()},
		FixtureSeasonalWeek: {},
	}
	lines := strings.Split(strings.TrimSuffix(FixtureTable(entries), "\n"), "\n")
	if len(lines) != 4 || !strings.Contains(lines[2], "seasonal-week") ||
		!strings.Contains(lines[2], "| 0 | 0 | 0% | 100% | 0% |") {
		t.Fatalf("missing or empty cohorts presented incorrectly: %q", lines)
	}
	if !strings.Contains(lines[3], "weekly-only-targets") ||
		!strings.HasSuffix(lines[3], "| 300 | 10 | 0% | 1.26% | 25.67% | 74.33% | 1% | 96.67% |") {
		t.Fatalf("incorrect rates or denominators: %q", lines[3])
	}
}
