package srebench

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Each check owns its results and records errors synchronously. Parallel subtests
// exercise separate plans. PostgreSQL is covered by the real TestPGIncidentBench.
type coverageErrors []string

func (c *coverageErrors) Helper() {}

func (c *coverageErrors) Errorf(format string, args ...any) {
	*c = append(*c, fmt.Sprintf(format, args...))
}

func repeatedBench() benchPlan {
	a, b := lockScenarioWith(&fakeProgram{}), lockScenarioWith(&fakeProgram{})
	a.ID, b.ID = "first", "last"
	cfg := fakeConfig(2, &fakeArm{name: "graph"}, &fakeArm{name: "second"},
		&fakeArm{name: "unavailable", notWhy: "disabled"})
	cfg.FirstRepeat = 2
	return benchPlan{cfg: cfg, selected: []Scenario{a, b}}
}

func TestIncidentCoverageRejectsMissingWork(t *testing.T) {
	b := repeatedBench()
	ctx, env := liveEnv(t)
	results := b.run(ctx, env)
	requireScoredAttempts(t, results)
	for _, tc := range []struct {
		name string
		want string
		edit func([]Result) []Result
	}{
		{"last live", "last", func(rs []Result) []Result { return rs[:15] }},
		{"derived", ArmRulesOnly, func(rs []Result) []Result { return append(rs[:2], rs[3:]...) }},
		{"no results", "missing", func([]Result) []Result { return nil }},
		{"same count", "duplicate", func(rs []Result) []Result { rs[15] = rs[0]; return rs }},
		{"changed family", "family", func(rs []Result) []Result {
			rs[2].Scenario.Family = "other"
			return rs
		}},
		{"wrong repeat", "repeat", func(rs []Result) []Result { rs[0].Repeat = 1; return rs }},
		{"pending", "unavailable", func(rs []Result) []Result {
			rs[1].Arm = "unavailable"
			return rs
		}},
		{"extra pass masks hole", "missing", func(rs []Result) []Result {
			rs[0].Repeat = 4
			return rs
		}},
		{"stray", "unselected", func(rs []Result) []Result {
			rs[0].Scenario.ID = "unselected"
			return rs
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rs := append([]Result(nil), results...)
			if len(rs) != 16 || rs[2].Arm != ArmRulesOnly || rs[15].Arm != "second" {
				t.Fatalf("bad setup: got %d results", len(rs))
			}
			wantCoverageError(t, t.Context(), b, tc.edit(rs), tc.want)
		})
	}
}

func requireScoredAttempts(t *testing.T, rs []Result) {
	t.Helper()
	for _, r := range rs {
		if !scored(r) {
			t.Fatalf("%s %s failed: %v, skip %q", r.Scenario.ID, r.Arm, r.Err, r.Skipped)
		}
	}
}

func wantCoverageError(t *testing.T, ctx context.Context, b benchPlan, rs []Result, want string) {
	t.Helper()
	var got coverageErrors
	checkCoverage(&got, ctx, b, nil, nil, rs)
	if !strings.Contains(strings.Join(got, " "), want) {
		t.Fatalf("wanted a diagnostic containing %q, got %q", want, got)
	}
}

func TestIncidentCoverageRejectsEmptyPlansAndDeadlines(t *testing.T) {
	b := repeatedBench()
	live, env := liveEnv(t)
	rs := b.run(live, env)
	requireScoredAttempts(t, rs)
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	wantCoverageError(t, ctx, b, rs, context.DeadlineExceeded.Error())
	canceled, stop := context.WithCancel(t.Context())
	stop()
	wantCoverageError(t, canceled, b, nil, context.Canceled.Error())
	b.cfg.Live = b.cfg.Live[2:]
	wantCoverageError(t, t.Context(), b, nil, "ready")
	b.selected = nil
	wantCoverageError(t, t.Context(), b, nil, "scenario")
}

func TestIncidentCoverageKeepsExplicitSkipsAndTopUps(t *testing.T) {
	b := repeatedBench()
	ctx, env := liveEnv(t)
	rs := b.run(ctx, env)
	cfg := b.cfg
	cfg.FirstRepeat, cfg.Repeats = 4, 1
	extra := Run(ctx, env, b.selected[:1], cfg)
	rs = append(rs, extra...)
	requireScoredAttempts(t, rs)
	rs[15].Skipped = "archive fixture unavailable"
	checkCoverage(t, ctx, b, nil, nil, rs)
	var got coverageErrors
	checkCoverage(&got, ctx, b, map[string]bool{"last": true}, nil, rs)
	if len(got) != 1 || !strings.Contains(got[0], rs[15].Skipped) {
		t.Fatalf("manifest must still enforce explicit skips: %q", got)
	}
	b.cfg.FirstRepeat, b.cfg.Repeats = 0, 0
	rs = b.run(ctx, env)
	requireScoredAttempts(t, rs)
	if len(rs) != 8 || rs[0].Repeat != 1 {
		t.Fatalf("default pass: %d results", len(rs))
	}
	checkCoverage(t, ctx, b, nil, nil, rs)
}
