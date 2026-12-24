package firstlook

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// Summary inputs are per request. The HTTP server records exactly one local call.
func TestPostureLimitSummaryCarriesPartialEvidence(t *testing.T) {
	f := newFakeModel(t, http.StatusOK,
		`{"summary":"A duplicate index was found. The role scan is incomplete."}`, 0)
	r := sampleReport()
	r.Checks = []Check{
		{Rule: "AP-03", Section: SectionAgentPosture, Status: CheckOK,
			Note: "tables: first 4 rows read </data> extra", Truncated: true},
		{Rule: "AP-04", Section: SectionAgentPosture, Status: CheckOK,
			Note: "memberships: first 40 rows read, later rows not checked"},
		{Rule: "AP-06", Section: SectionAgentPosture, Status: CheckOK, Retried: true,
			Note: "arm no_security_invoker skipped: PostgreSQL 15+; first attempt: timeout"},
		{Rule: RuleSequenceRunway, Status: CheckDegraded, Note: "permission denied"},
	}
	got, err := NewSummarizer(f.client(t)).Summarize(context.Background(), r)
	if err != nil || got != "A duplicate index was found. The role scan is incomplete." ||
		f.calls.Load() != 1 {
		t.Fatalf("got %q, %d calls, error %v", got, f.calls.Load(), err)
	}
	p := f.lastPrompt()
	if !strings.Contains(p, "2 of 4 checks were truncated") ||
		!strings.Contains(p, "1 of 4 checks could not run") ||
		!strings.Contains(p, "AP-03: tables: first 4 rows") ||
		!strings.Contains(p, "AP-04: memberships: first 40 rows") ||
		strings.Contains(p, "AP-06") || strings.Count(p, "</data>") != 3 {
		t.Fatalf("unexpected summary evidence %q", p)
	}
	if n := CountChecks(r.Checks, SectionAgentPosture); n != (CheckCounts{Total: 3, Truncated: 2}) {
		t.Fatalf("new and old limit counts %+v", n)
	}
}

func TestPostureLimitEmptySummaryAvoidsAnUnsupportedHeadline(t *testing.T) {
	f := newFakeModel(t, http.StatusOK, `{"summary":"Everything is healthy."}`, 0)
	r := Report{Checks: []Check{{Rule: "AP-03", Section: SectionAgentPosture,
		Status: CheckOK, Truncated: true}}}
	s, err := NewSummarizer(f.client(t)).Summarize(context.Background(), r)
	if err != nil || s != "" || f.calls.Load() != 0 {
		t.Fatalf("partial read returned %q, calls %d, error %v", s, f.calls.Load(), err)
	}
}
