package rubric

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/firstlook"
)

// No shared state. Evaluate reads an immutable report and does not call a database.
func TestPostureLimitGradeEvidence(t *testing.T) {
	const section = firstlook.SectionAgentPosture
	legacy := "relations: first 50,000 rows read, later rows not checked"
	for _, tc := range []struct {
		name, note, severity string
		cut, retry           bool
		want                 Status
	}{
		{"complete", "", "", false, false, StatusPass},
		{"version", "arm future skipped: needs PostgreSQL 99+", "", false, false, StatusPass},
		{"retried", "first attempt: timeout", "", false, true, StatusPass},
		{"structured", "", "", true, false, StatusUnknown},
		{"old report", legacy, "", false, false, StatusUnknown},
		{"cut after retry", legacy + "; first attempt: timeout", "", true, true, StatusUnknown},
		{"warning", "", "warning", true, false, StatusFail},
		{"critical", "", "critical", true, false, StatusFail},
		{"info", "", "info", true, false, StatusWarn},
	} {
		r := firstlook.Report{ID: 77, Checks: []firstlook.Check{{
			Rule: "AP-03", Section: section, Status: firstlook.CheckOK,
			Truncated: tc.cut, Retried: tc.retry, Note: tc.note,
		}}}
		if tc.severity != "" {
			r.Checks[0].Status = firstlook.CheckFinding
			r.Items = []firstlook.Item{{Rule: "AP-03", Section: section, Severity: tc.severity}}
		}
		got := one(t, CheckSpec{ID: "security.ap03", Source: SourcePosture, Ref: "AP-03",
			Weight: 3}, Inputs{FirstLook: FirstLookInput{Found: true, Report: r}})
		if got.Status != tc.want || len(got.Evidence) != 1 ||
			got.Evidence[0] != "first_look:77#AP-03" ||
			strings.Contains(got.Reason, "truncated") != (tc.want == StatusUnknown) {
			t.Errorf("%s = %+v, want %s with the original evidence", tc.name, got, tc.want)
		}
	}
}

func TestPostureLimitCatalogCoverageStaysInDenominator(t *testing.T) {
	spec := CheckSpec{ID: "catalog", Ref: firstlook.RuleInvalidIndex,
		Source: SourceFirstLook, Weight: 2}
	r := Rubric{Version: Version, Dimensions: []Dimension{{ID: "catalog",
		Checks: []CheckSpec{spec}}}}
	report := firstlook.Report{ID: 7, Checks: []firstlook.Check{{
		Rule: spec.Ref, Status: firstlook.CheckOK, Truncated: true,
	}}}
	result := Evaluate(r, Inputs{FirstLook: FirstLookInput{Found: true, Report: report}})
	grade := Compute(r, result)
	if len(result) != 1 || result[0].Status != StatusUnknown ||
		!strings.Contains(result[0].Reason, "truncated") || grade.CoveragePct != 0 ||
		grade.OverallScore != 0 || grade.Dimensions[0].applicable != spec.Weight {
		t.Fatalf("partial catalog result %+v, grade %+v", result, grade)
	}
}
