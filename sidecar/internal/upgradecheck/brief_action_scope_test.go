package upgradecheck

import (
	"slices"
	"strings"
	"testing"
)

// Composition is pure. Use the same skip reasons as the live U5 probes.
func actionScopeReport(from, to int, method, provider string) Report {
	in := input{src: source{major: from, locProvider: provider},
		target: Target{Major: to, Method: method}}
	u5 := Check{ID: "U5", Status: Pass, Rows: []Row{}}
	if why := dbCollationArm(in); why != "" {
		u5.Skipped = append(u5.Skipped, "database: "+why)
	}
	if why := ftsIndexArm(in); why != "" {
		for _, kind := range []string{"index", "stored", "review"} {
			u5.Skipped = append(u5.Skipped, kind+": "+why)
		}
	}
	rep := truthReport(u5, method)
	rep.SourceMajor, rep.SourceVersionNum, rep.Target.Major = from, from*10000, to
	return rep
}

func TestBriefActionScopePriorPaths(t *testing.T) {
	t.Parallel()
	for _, rep := range []Report{
		actionScopeReport(16, 17, PGUpgrade, "i"),
		actionScopeReport(17, 18, PGUpgrade, "c"),
		actionScopeReport(18, 19, Logical, "i"),
		actionScopeReport(18, 19, BlueGreen, "c"),
	} {
		b := newBrief(rep, briefFacts{}, BriefOptions{})
		step := stepIndex(t, b, "reindex_plan")
		const prior = "No index rebuilds identified"
		b.Checklist[2].Detail = prior
		if step.Order != 3 || step.Detail != prior || briefHash(b) != b.Hash {
			t.Errorf("changed prior PG%d to %d %s checklist or hash: %+v",
				rep.SourceMajor, rep.Target.Major, rep.Target.Method, step)
		}
	}
}

func TestBriefActionScopeLibc(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"clean", "unreadable", "gap first", "gap last"} {
		rep := actionScopeReport(18, 19, PGUpgrade, "c")
		c := &Check{ID: objects19Key, Title: "Objects that block PostgreSQL 19", Status: Pass}
		rep.PG19Objects = c
		if mode == "unreadable" {
			c.gap("Could not check btree_gist conflicts.", pgErr("42P01"))
		}
		const gap = "Could not check cast conflicts."
		if mode == "gap first" {
			c.gap(gap, pgErr("42P01"))
		}
		if strings.HasPrefix(mode, "gap") {
			c.recordRisk(objectRisk{kind: "btree_gist", action: network19Action}, nil, 1)
		}
		if mode == "gap last" {
			c.gap(gap, pgErr("42P01"))
		}
		b := newBrief(rep, briefFacts{}, BriefOptions{})
		detail := strings.ToLower(stepIndex(t, b, "reindex_plan").Detail)
		if len(b.CollationReindex.Skipped) != 3 || !strings.Contains(detail, "collation") ||
			!strings.Contains(detail, "rebuild") || strings.Contains(detail, "text") {
			t.Errorf("%s: qualify the result by the collation check alone: %s", mode, detail)
		}
		if strings.HasPrefix(mode, "gap") {
			first := b.Checklist[0].Detail
			if strings.Count(first, "native inet_ops") != 1 || !strings.Contains(first, gap) ||
				!slices.Contains(b.Blockers.Unknown, objects19Key) {
				t.Errorf("%s: expected one replacement and the separate gap: %s", mode, first)
			}
		}
	}
}

func TestBriefActionScopeDatabaseSkip(t *testing.T) {
	t.Parallel()
	rep := actionScopeReport(14, 19, PGUpgrade, "c")
	rep.PG19Objects = &Check{ID: objects19Key, Status: Pass}
	b := newBrief(rep, briefFacts{}, BriefOptions{})
	if skips := b.CollationReindex.Skipped; len(skips) != 4 ||
		!strings.HasPrefix(skips[0], "database: ") {
		t.Fatalf("expected the database skip before all three text skips: %v", skips)
	}
	detail := strings.ToLower(stepIndex(t, b, "reindex_plan").Detail)
	if !strings.Contains(detail, "collation") || strings.Contains(detail, "text") {
		t.Errorf("database skip hid the text skip: %s", detail)
	}
}
