package upgradecheck

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Distinguish known candidate names from gaps that can hide overlap.
// Composition is stateless. The saved-brief handoff has a separate live test.
func TestPG19ScopeDriftEligibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		c       Check
		propose bool
	}{
		{"separate", scopeCandidate("public.other", 1), true},
		{"overlap", scopeCandidate("public.notes_a", 1), false},
		{"overflow", scopeCandidate("public.other", 2), false},
		{"denied", Check{ID: "U5", Status: Unknown, SQLState: "42501", Incomplete: true}, false},
	} {
		in := baseInput()
		in.Change = VersionChange{Old: 180007, New: 190000}
		in.Tables = nil
		f := briefFacts{reindex: in.Brief.CollationReindex.Items, reindexTotal: 1}
		r := truthReport(tc.c, PGUpgrade)
		b := newBrief(r, f, BriefOptions{})
		b.QueryTime = in.Brief.QueryTime
		in.Brief = &b
		d := buildPostUpgrade(in)
		steps := d.Plan.Steps
		if tc.propose {
			if len(steps) != 1 || steps[0].ProposedSQL != "REINDEX INDEX CONCURRENTLY public.notes_a" {
				t.Errorf("%s lost verified index candidate: %+v", tc.name, d)
			}
		} else if len(steps) != 0 || len(d.Operator) == 0 {
			t.Errorf("%s proposed without verifying overlap: %+v", tc.name, d)
		}
	}
}

func scopeCandidate(name string, total int) Check {
	return Check{ID: "U5", Status: Warn, Incomplete: true, Total: total,
		Totals: map[string]int{"review": total},
		Rows:   []Row{{"kind": "review", "object_type": "partial index", "name": name}}}
}

func TestPG19ScopeOperatorStatistics(t *testing.T) {
	t.Parallel()
	for _, major := range []int{17, 18, 19} {
		r := truthReport(Check{}, PGUpgrade)
		r.SourceMajor, r.Target.Major = major-1, major
		b := newBrief(r, briefFacts{}, BriefOptions{})
		step := stepIndex(t, b, "post_upgrade")
		if step.Owner != "operator" || !strings.Contains(strings.ToLower(step.Detail), "analy") {
			t.Errorf("PG%d cluster maintenance needs the operator: %+v", major, step)
		}
		if major == 19 && strings.Count(step.Detail, "vacuumdb --all") != 2 {
			t.Errorf("lost the two cluster-wide passes: %s", step.Detail)
		}
	}
}

func TestPG19ScopeEarlierSettings(t *testing.T) {
	c := Check{ID: "U6", Status: Warn, Total: 1, Reason: "Check startup configuration.",
		Rows: []Row{{"name": "stats_temp_directory", "source": "configuration file",
			"change": "Remove this before starting PostgreSQL 16."}}}
	r := truthReport(c, PGUpgrade)
	r.SourceMajor, r.Target.Major = 14, 16
	assertEarlierWarning(t, newBrief(r, briefFacts{}, BriefOptions{}), c)
	d := newDB(t, "")
	if d.major >= 16 {
		// These source majors lack the real renamed parameter.
		return
	}
	d.exec(t, "ALTER DATABASE "+pgx.Identifier{d.name}.Sanitize()+
		" SET force_parallel_mode=on")
	d.pool.Reset()
	target := Target{Major: 16, Provider: "self-managed"}
	rep, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil {
		t.Fatal(err)
	}
	c = mustCheck(t, rep, "U6")
	if c.Status != Warn || c.Total != 1 || c.Rows[0]["name"] != "force_parallel_mode" {
		t.Fatalf("missing effective setting on source: %+v", c)
	}
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertEarlierWarning(t, b, c)
}

func assertEarlierWarning(t *testing.T, b Brief, c Check) {
	t.Helper()
	if b.Settings == nil || b.Settings.Status != Warn || b.Settings.Total != 1 ||
		len(b.Settings.Rows) != 1 || b.Settings.Rows[0]["name"] != c.Rows[0]["name"] ||
		!strings.Contains(stepIndex(t, b, "resolve_blockers").Detail, c.Reason) {
		t.Errorf("missing earlier U6 exposure: %+v checklist=%+v", b.Settings, b.Checklist)
	}
	for _, item := range b.Blockers.Items {
		if item.Check == "U6" {
			t.Errorf("conditional setting became a restore blocker: %+v", item)
		}
	}
}
