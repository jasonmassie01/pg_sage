//go:build cgo

package migration

import (
	"strings"
	"testing"
)

func TestPG19ConflictSelectGuidance(t *testing.T) {
	t.Parallel()
	const sql = "INSERT INTO app.t VALUES (1) ON CONFLICT (id) DO SELECT RETURNING id;"
	rep := mustReview(t, nil, sql, ReviewOptions{PGVersion: 19})
	if len(rep.Statements) != 1 || rep.Verdict != VerdictReview || rep.ExitCode() != 1 {
		t.Fatalf("want one conflict statement requiring review, got %+v", rep)
	}
	st := rep.Statements[0]
	if st.Status != StatementKnown || len(st.Hazards) != 1 || st.GuardedRewrite != "" {
		t.Fatalf("want a recognized conflict hazard without a rewrite, got %+v", st)
	}
	h := st.Hazards[0]
	if h.RuleID != "dml_conflict_select" || h.Table != "app.t" {
		t.Fatalf("want DO SELECT advice for app.t, got %+v", h)
	}
	for _, check := range []string{"unique arbiter", "concurrent writers", "RETURNING"} {
		if !strings.Contains(h.SafeAlternative, check) {
			t.Errorf("DO SELECT advice missing %q: %q", check, h.SafeAlternative)
		}
	}
}

func TestPG19RejectKeywordLookalikes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql string }{
		{"copy_dotted_I", "COPY app.t FROM STDIN (ON_ERROR ignore, LOG_VERBOSITY s\u0130lent);"},
		{"conflict_long_s", "INSERT INTO app.t VALUES (1) ON CONFLICT (id) " +
			"DO SELECT FOR \u017fHARE RETURNING id;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := mustReview(t, nil, tc.sql, ReviewOptions{PGVersion: 19})
			if len(rep.Statements) != 1 || rep.Verdict != VerdictReview || rep.ExitCode() != 1 {
				t.Fatalf("want a single review with exit code 1, got %+v", rep)
			}
			st := rep.Statements[0]
			if st.Status != StatementUnrecognized || st.Verdict != VerdictReview ||
				len(st.Hazards) != 0 || len(st.Annotations) != 0 || st.GuardedRewrite != "" {
				t.Errorf("want unrecognized input without specific advice, got %+v", st)
			}
		})
	}
}
