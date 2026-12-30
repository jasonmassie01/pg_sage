package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Compose real briefs from catalog results. Composition has no shared state.
// TestPG19ObjectsNetwork and TestPG19ObjectsFailedRead exercise the live probes.
func TestBriefActionNetwork(t *testing.T) {
	t.Parallel()
	rep := truthReport(Check{}, PGUpgrade)
	rep.PG19Objects = &Check{ID: objects19Key, Title: "Objects that block PostgreSQL 19",
		Status: Block, Total: 1, Totals: map[string]int{"btree_gist": 1},
		Rows: []Row{{"kind": "btree_gist", "object": "public.network"}}}
	b := newBrief(rep, briefFacts{}, BriefOptions{})
	first := stepIndex(t, b, "resolve_blockers")
	if len(b.Checklist) != 7 || first.Order != 1 || first.Owner != "operator" ||
		len(b.Blockers.Items) != 1 || b.Blockers.Items[0].Total != 1 {
		t.Fatalf("lost the operator's pre-upgrade blocker: %+v", b.Blockers)
	}
	for _, phrase := range []string{"before pg_upgrade", "replace", "btree_gist",
		"native inet_ops", "REINDEX cannot", "(pg19_objects)"} {
		if !strings.Contains(strings.ToLower(first.Detail), strings.ToLower(phrase)) {
			t.Errorf("missing %q from the operator step: %s", phrase, first.Detail)
		}
	}
	if b.CollationReindex.Total != 0 || len(b.CollationReindex.Items) != 0 {
		t.Fatalf("a class change became ordinary reindex work: %+v", b.CollationReindex)
	}
	checkTextScope(t, b)
}

func checkTextScope(t *testing.T, b Brief) {
	t.Helper()
	step := stepIndex(t, b, "reindex_plan")
	detail := strings.ToLower(step.Detail)
	if step.Order != 3 || !strings.Contains(detail, "collation") ||
		!strings.Contains(detail, "text") || !strings.Contains(detail, "rebuild") ||
		strings.Contains(detail, "btree_gist") || strings.Contains(detail, "inet_ops") {
		t.Errorf("step 3 must limit the negative to the inspected indexes: %+v", step)
	}
}

func TestBriefActionMissingNetworkRead(t *testing.T) {
	t.Parallel()
	rep := truthReport(Check{}, PGUpgrade)
	c := &Check{ID: objects19Key, Status: Pass, Title: "Objects that block PostgreSQL 19"}
	rep.PG19Objects = c
	clean := newBrief(rep, briefFacts{}, BriefOptions{})
	if clean.Blockers.Summary != NoBlockersFound ||
		strings.Contains(clean.Checklist[0].Detail, "btree_gist") {
		t.Fatalf("clear network check triggered an action: %+v", clean.Checklist[0])
	}
	checkTextScope(t, clean)
	const gap = "Could not check btree_gist conflicts."
	c.gap(gap, pgErr("42P01"))
	for _, count := range []int{0, 1} {
		if count == 1 {
			c.recordRisk(objectRisk{kind: "cast", action: "Resolve the uuid cast."}, nil, 1)
		}
		b := newBrief(rep, briefFacts{}, BriefOptions{})
		requireHonestBrief(t, b, count)
		first := b.Checklist[0].Detail
		if !strings.Contains(first, gap) || strings.Contains(first, "inet_ops") ||
			strings.Contains(first, "Verify pg19_objects") ||
			!slices.Contains(b.Blockers.Unknown, objects19Key) || b.PG19Objects.SQLState != "42P01" {
			t.Errorf("lost the gap or invented a known network conflict: %s", first)
		}
		checkTextScope(t, b)
	}
}

func TestBriefActionMixedSettings(t *testing.T) {
	t.Parallel()
	for _, total := range []int{2, MaxRows + 1} {
		stored := make([]Row, total-1)
		for i := range stored {
			stored[i] = Row{"source": "routine", "name": "escape_string_warning"}
		}
		stored[0]["source"] = "database"
		lock := Row{"source": "command line", "name": lockSetting, "setting": "64"}
		c := Check{ID: "U6", Total: total}
		settingVerdict(&c, Target{Major: 19, Method: PGUpgrade}, nil, stored, []Row{lock})
		b, settings, _ := reviewBrief(t, c, "self-managed")
		if len(b.Blockers.Items) != 1 || b.Blockers.Items[0].Total != total-1 ||
			settings.Status != Block || settings.Total != total ||
			len(settings.Rows) != min(total, MaxRows) || !slices.ContainsFunc(settings.Rows,
			func(r Row) bool { return r["name"] == lockSetting && r["change"] == lockReview }) {
			t.Fatalf("lost mixed evidence: %+v", settings)
		}
		first := stepIndex(t, b, "resolve_blockers").Detail
		requireLockRehearsal(t, b)
		if !strings.Contains(first, fmt.Sprintf("(%d)", total-1)) ||
			!strings.Contains(first, "restore") || strings.Contains(first, "capacity") {
			t.Errorf("distinguish settings reviewed from restore failures: %s", first)
		}
	}
}
