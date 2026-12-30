package upgradecheck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// No shared runtime state. The real copy experiments measure the behavior
// separately from these checks of the operator's report and action sequence.
func TestBehavior19Rehearsal(t *testing.T) {
	t.Parallel()
	for major := 14; major <= 18; major++ {
		r := actionScopeReport(major, 19, PGUpgrade, "c")
		b := newBrief(r, briefFacts{}, BriefOptions{})
		step := stepIndex(t, b, "rehearsal")
		if step.Owner != "operator" || step.Order >= stepIndex(t, b, "cutover").Order ||
			len(b.Checklist) != 7 || briefHash(b) != b.Hash {
			t.Fatalf("rehearsal changed steps or owner: %+v", step)
		}
		verifyBehavior19(t, step.Detail)
		o, s := copyFixture()
		o.SourceMajor = major
		s.ID.Version = major * 10000
		for _, missing := range []bool{true, false} {
			s.Members[0].Allowed = !missing
			report := surveyCopy(t.Context(), o, func(_ context.Context,
				q copyRequest) (copySnapshot, error) {
				sample := s
				if !q.Inventory {
					sample.DB = q.DB
				}
				return sample, nil
			})
			if report.Blockers != 0 || report.Complete == missing ||
				(report.Status == Block) != missing {
				t.Errorf("behavior warnings changed local verdict: %+v", report)
			}
			checkCopyTopics(t, report, step.Detail)
		}
	}
}

func checkCopyTopics(t *testing.T, r CopyReport, detail string) {
	t.Helper()
	data, err := json.Marshal(r)
	var doc struct {
		Checks []string `json:"rehearsal_checks"`
	}
	if err != nil || json.Unmarshal(data, &doc) != nil || len(doc.Checks) != 3 {
		t.Errorf("missing copy rehearsal guidance on PG%d", r.SourceMajor)
		return
	}
	for _, line := range doc.Checks {
		if line == "" || strings.Count(detail, line) != 1 {
			t.Errorf("different guidance in browser and CLI: %q vs %q", detail, line)
		}
	}
	verifyBehavior19(t, strings.Join(doc.Checks, " "))
}

func verifyBehavior19(t *testing.T, advice string) {
	t.Helper()
	text := strings.ToLower(advice)
	for _, want := range []string{"jit", "off", "time", "queries", "available", "toast",
		"lz4", "pglz", "new", "copied", "parallel vacuum", "cost", "share", "delay"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %q", want, advice)
		}
	}
}

func TestBehavior19Scope(t *testing.T) {
	t.Parallel()
	for _, report := range []Report{
		actionScopeReport(16, 17, PGUpgrade, "i"),
		actionScopeReport(17, 18, PGUpgrade, "c"),
		actionScopeReport(17, 19, Logical, "c"),
		actionScopeReport(18, 19, BlueGreen, "i"),
	} {
		b := newBrief(report, briefFacts{}, BriefOptions{})
		step := stepIndex(t, b, "rehearsal")
		const prior = "Upgrade the copy, refresh its statistics, and compare your ten most used queries."
		if step.Detail != prior || b.Hash != briefHash(b) {
			t.Errorf("changed method %s on PG%d: %+v", b.Method, b.Target.Major, step)
		}
	}
	o, _ := copyFixture()
	r := surveyCopy(t.Context(), o, nil)
	data, err := json.Marshal(r)
	if err != nil || strings.Contains(string(data), "rehearsal_checks") ||
		r.Status != Unknown || r.Problem == "" {
		t.Errorf("advice without a verified server: %s", data)
	}
}

func TestSourceCopyContradictoryPass(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"rows", "state"} {
		o, s := copyFixture()
		r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			if q.Inventory {
				return s, nil
			}
			part := s
			part.DB = q.DB
			part.Checks = append([]Check(nil), s.Checks...)
			if q.DB.OID == 5 {
				if kind == "rows" {
					part.Checks[0].Rows = []Row{{"object": "postgres"}}
				} else {
					part.Checks[0].SQLState = "57P01"
				}
			}
			return part, nil
		})
		if r.Complete || r.Status != Unknown || len(r.Databases) != 3 ||
			!strings.Contains(r.Databases[1].Gap, "database_defaults") {
			t.Errorf("%s: inconsistent evidence passed: %+v", kind, r)
		}
	}
}
