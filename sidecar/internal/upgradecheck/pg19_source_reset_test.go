package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const testSourceReset = "Reset the escape_string_warning default on the source database, " +
	"even if it is on."

// The native fixture tests a real SET and RESET and reads this revision after restarting 19.
// Parallel cases below use independent synthetic catalog snapshots and saved rows.
func TestPG19SourceResetDetail(t *testing.T) {
	for major := 14; major <= 18; major++ {
		for _, gap := range []bool{false, true} {
			t.Run(fmt.Sprintf("pg%d/gap=%t", major, gap), func(t *testing.T) {
				t.Parallel()
				r := sourceResetReport(major, "example", "example", "on", gap)
				b := newBrief(r, briefFacts{}, BriefOptions{})
				requireSourceInstruction(t, b)
				lockGap19Blockers(t, b, 1)
				requireLockRehearsal(t, b)
				first := stepIndex(t, b, "resolve_blockers")
				if strings.Contains(first.Detail, "U2") != gap {
					t.Errorf("unrelated extension uncertainty changed: %s", first.Detail)
				}
				saved := lockGap19Reopen(t, b)
				if stepIndex(t, saved, "resolve_blockers") != first {
					t.Error("opened revision lost the original source instruction")
				}
			})
		}
	}
}

func sourceResetReport(major int, database, object, value string, gap bool) Report {
	roles := []Row{{"source": "database", "object": object, "name": db19Warning, "setting": value}}
	input := lockGap19Input{roles: roles, files: []Row{observedLockRow("configuration file", "")}}
	r := input.report()
	r.Database = database
	r.SourceMajor, r.SourceVersionNum = major, major*10000
	for i, c := range r.Checks {
		if gap && c.ID == "U2" {
			r.Checks[i].Status = Unknown
			r.Checks[i].Reason = "Missing comparison."
		}
	}
	return r
}

func requireSourceInstruction(t *testing.T, b Brief) {
	t.Helper()
	if len(b.Checklist) != 7 || b.Settings == nil || b.Settings.Total != 2 {
		t.Fatalf("lost evidence, steps=%d, settings=%+v", len(b.Checklist), b.Settings)
	}
	first := b.Checklist[0]
	if first.Step != "resolve_blockers" || first.Owner != "operator" ||
		!strings.HasSuffix(first.Detail, ". "+testSourceReset) ||
		strings.Count(first.Detail, testSourceReset) != 1 || strings.Contains(first.Detail, ".. ") {
		t.Errorf("first step must name the reset exactly once: %s", first.Detail)
	}
	for _, s := range b.Checklist[1:] {
		if strings.Contains(s.Detail, testSourceReset) {
			t.Errorf("reset repeated in %s", s.Step)
		}
	}
	old := b
	old.Checklist = slices.Clone(b.Checklist)
	old.Checklist[0].Detail = strings.TrimSuffix(first.Detail, " "+testSourceReset)
	if briefHash(old) == b.Hash {
		t.Error("the source instruction is missing from the saved content hash")
	}
}

func TestPG19SourceResetSubject(t *testing.T) {
	for _, tc := range []struct{ name, db, subject, flag string }{
		{"quoted", `Shop "East"`, `"Shop ""East"""`, "off"},
		{"keyword", "select", `"select"`, "yes"},
		{"unicode", "市場", `"市場"`, "0"},
		{"literal", "current connection", `"current connection"`, "on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := sourceResetReport(18, tc.db, tc.subject, tc.flag, false)
			b := newBrief(r, briefFacts{}, BriefOptions{})
			requireSourceInstruction(t, b)
			if strings.Contains(b.Checklist[0].Detail, tc.subject) {
				t.Error("catalog text was interpolated into the instruction")
			}
		})
	}
}

func TestPG19SourceResetScope(t *testing.T) {
	for _, name := range []string{"other", "role", "routine", "client", "cluster", "inherited",
		"empty", "missing", "bad-flag", "same-name", "old", "current", "logical",
		"wrong-key", "no-check"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := sourceResetReport(18, "example", "example", "on", false)
			b := newBrief(r, briefFacts{}, BriefOptions{})
			mutateSourceContext(&b, name)
			steps := checklist(b, nil)
			if len(steps) != 7 || !strings.Contains(steps[0].Detail, "U6") ||
				strings.Contains(steps[0].Detail, "Reset ") || steps[0].Owner != "operator" {
				t.Errorf("unsupported or lost action for %s: %+v", name, steps)
			}
		})
	}
}

func mutateSourceContext(b *Brief, name string) {
	r := b.Settings.Rows[0]
	switch name {
	case "other":
		r["object"] = "shop"
	case "role", "routine", "client":
		r["source"] = name
	case "cluster":
		r["source"], r["object"] = "global", "all roles and databases"
	case "inherited":
		r["object"] = "current connection"
	case "empty":
		r["object"] = ""
	case "missing":
		b.Database = ""
	case "bad-flag":
		r["setting"] = "maybe"
	case "same-name":
		b.Database, r["object"] = `"Example"`, `"Example"`
	case "old":
		b.Source.Major = 13
	case "current":
		b.Source.Major = 19
	case "logical":
		b.Method = Logical
	case "wrong-key":
		r["name"] = stringMode
	case "no-check":
		b.Settings = nil
	}
}
