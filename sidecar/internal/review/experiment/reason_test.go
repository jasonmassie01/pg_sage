package experiment

import (
	"strings"
	"testing"
)

func sourceState() State {
	return State{DatabaseOID: 1, RelationOID: 2, FileNode: 3, Attribute: 1, TypeOID: 23,
		Target: 1, Default: 100, DefaultSource: "default", Major: 17, Rows: 12000,
		Bytes: 440 << 10}
}

// review-rest-02: writes to a live table move its size and reltuples; only
// identity, the prior setting or growth past the fidelity bound is drift.
func TestSourceDriftReason(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*State)
		want   string
	}{
		"unchanged":    {func(*State) {}, ""},
		"one page":     {func(s *State) { s.Bytes += 8192 }, ""},
		"autoanalyze":  {func(s *State) { s.Rows *= 1.04 }, ""},
		"shrank 4%":    {func(s *State) { s.Rows *= 0.96; s.Bytes -= s.Bytes / 25 }, ""},
		"bulk load":    {func(s *State) { s.Rows *= 1.2 }, "by over 5%"},
		"bytes grew":   {func(s *State) { s.Bytes += s.Bytes / 10 }, "by over 5%"},
		"rewritten":    {func(s *State) { s.FileNode++ }, "drifted"},
		"recreated":    {func(s *State) { s.RelationOID++ }, "drifted"},
		"retargeted":   {func(s *State) { s.Target = 2 }, "drifted"},
		"default":      {func(s *State) { s.Default = 200 }, "drifted"},
		"source":       {func(s *State) { s.DefaultSource = "configuration file" }, "drifted"},
		"retyped":      {func(s *State) { s.TypeOID = 20 }, "drifted"},
		"other column": {func(s *State) { s.Attribute = 2 }, "drifted"},
		"inherited":    {func(s *State) { s.Inherited = true }, "drifted"},
		"database":     {func(s *State) { s.DatabaseOID++ }, "drifted"},
		"upgraded":     {func(s *State) { s.Major++ }, "drifted"},
	} {
		before, after := sourceState(), sourceState()
		tc.mutate(&after)
		got := driftReason(&before, &after)
		if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: reason %q, want %q", name, got, tc.want)
		}
	}
}

// review-rest-04: a probe that matched nothing measured nothing.
func TestZeroMatchProbeIsInconclusive(t *testing.T) {
	out := &Result{Before: &Measurement{Estimate: 40}, Control: &Measurement{Estimate: 40},
		After: &Measurement{Estimate: 1}}
	if got := outcomeReason(out); !strings.Contains(got, "matched no rows") ||
		strings.Contains(got, "improvement") {
		t.Fatalf("zero-match reason %q", got)
	}
	out = &Result{Before: &Measurement{Actual: 50, ErrorRows: 40},
		Control: &Measurement{Actual: 50, ErrorRows: 40}, After: &Measurement{Actual: 50,
			ErrorRows: 39}}
	if got := outcomeReason(out); !strings.Contains(got, "no material improvement") {
		t.Fatalf("no-improvement reason %q", got)
	}
	out.After.ErrorRows = 0
	if got := outcomeReason(out); got != "" {
		t.Fatalf("improvement refused: %q", got)
	}
}
