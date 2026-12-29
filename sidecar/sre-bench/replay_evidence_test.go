package srebench

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/sre-bench/replay"
)

// Test the report boundary independently of replay_db_test's live cohort.
// Parallel cases use their own result slices and one immutable corpus.
func TestReplayEvidence(t *testing.T) {
	cases, err := replay.Corpus()
	if err != nil || len(cases) < 2 {
		t.Fatalf("missing corpus controls: %d %v", len(cases), err)
	}
	cases = cases[:2]
	arms := []LiveArm{CausalGraph{}}
	names := []string{arms[0].Name()}
	meta := ReplayMeta{Arms: names, Gated: names}
	for _, mode := range []string{"full", "empty", "missing", "duplicate", "skip", "error", "repeat"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var rs []Result
			for _, c := range cases {
				rs = append(rs, Result{Arm: names[0], Scenario: ReplayScenario(c), Repeat: 1})
			}
			want := mode
			switch mode {
			case "empty":
				rs, want = nil, "missing"
			case "missing":
				rs = rs[:1]
			case "duplicate":
				rs[1] = rs[0]
			case "skip":
				rs[1].Skipped, want = "arm unavailable", "arm unavailable"
			case "error":
				rs[0].Err, want = errors.New("export lost"), "export lost"
			case "repeat":
				rs[0].Repeat = 2
			}
			checkReplayEvidence(t, cases, arms, rs, meta, want)
		})
	}
}

func checkReplayEvidence(t *testing.T, cases []replay.Case, arms []LiveArm, rs []Result,
	meta ReplayMeta, want string) {
	t.Helper()
	var got coverageErrors
	report := replayEvidence(&got, cases, arms, rs, meta)
	if len(report.Runs) != len(rs) || report.Cases != 2 {
		t.Fatalf("raw result count %d/%d, case count %d", len(report.Runs), len(rs), report.Cases)
	}
	if want == "full" {
		if len(got) != 0 {
			t.Errorf("complete run refused: %q", got)
		}
	} else if !strings.Contains(strings.Join(got, " "), want) {
		t.Errorf("wanted diagnostic containing %q, got %q", want, got)
	}
}
