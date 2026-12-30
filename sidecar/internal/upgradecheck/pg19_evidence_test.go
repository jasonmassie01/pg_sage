package upgradecheck

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// Inject inconsistent evidence at the composition boundary. The live
// snapshot test separately checks that production does only one comparison.
func TestPG19EvidenceNoContradictoryBrief(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		f    briefFacts
		id   string
	}{
		{"timeout", briefFacts{installed: []extension{{"vector", "0.8.1"}},
			availableWhy: "target comparison timed out"}, "U2"},
		{"installed", briefFacts{installedErr: pgErr("42501")}, "U2"},
		{"indexes", briefFacts{reindexErr: pgErr("42501")}, "U5"},
	} {
		b := newBrief(truthReport(Check{}, PGUpgrade), tc.f, BriefOptions{})
		requireHonestBrief(t, b, 0)
		if !slices.Contains(b.Blockers.Unknown, tc.id) {
			t.Errorf("%s: missing dependency %s: %+v", tc.name, tc.id, b.Blockers)
		}
	}
	r := truthReport(Check{}, PGUpgrade)
	r.Checks = slices.Delete(r.Checks, 2, 3)
	b := newBrief(r, briefFacts{}, BriefOptions{})
	requireHonestBrief(t, b, 0)
	if !slices.Contains(b.Blockers.Unknown, "U3") {
		t.Errorf("missing check was counted as observed: %+v", b.Blockers)
	}
}

func TestPG19EvidenceExtensionRefusal(t *testing.T) {
	t.Parallel()
	f := briefFacts{installed: []extension{{"vector", "0.8.1"}}, available: map[string][]string{}}
	for _, status := range []Status{Pass, Block, Unknown} {
		u2 := Check{ID: "U2", Title: "Extensions", Status: status}
		b := newBrief(truthReport(u2, PGUpgrade), f, BriefOptions{})
		doc, err := json.Marshal(b)
		if err != nil || len(b.ExtensionPath.Items) != 1 || !b.ExtensionPath.Items[0].Blocker ||
			len(b.Blockers.Items) != 1 || b.Blockers.Items[0].Check != "U2" ||
			!strings.Contains(b.Checklist[0].Detail, "U2") ||
			strings.Contains(strings.ToLower(string(doc)), NoBlockersFound) {
			t.Errorf("U2=%s conflicting summary: %+v err=%v", status, b.Blockers, err)
		}
		if status == Unknown {
			requireHonestBrief(t, b, 1)
		}
	}
}

func TestPG19EvidenceStoredPhonetics(t *testing.T) {
	probe := newDB(t, "")
	d := probe
	if d.major >= 15 {
		d = newDB(t, "LOCALE_PROVIDER icu ICU_LOCALE 'und' LC_COLLATE 'C' LC_CTYPE 'C'")
	}
	d.exec(t, "CREATE EXTENSION fuzzystrmatch", "CREATE SCHEMA other",
		"CREATE FUNCTION other.soundex(text) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT $1'",
		`CREATE TABLE public.people(id int PRIMARY KEY, name text,
          phon text GENERATED ALWAYS AS (soundex(name)) STORED,
          meta text GENERATED ALWAYS AS (dmetaphone(name)) STORED,
          custom text GENERATED ALWAYS AS (other.soundex(name)) STORED)`,
		"CREATE INDEX people_phon ON public.people(phon)")
	c, b := truthTextBrief(t, d)
	if d.major < 15 {
		// On libc the ASCII rule changes soundex, but dmetaphone keeps its provider.
		re := b.CollationReindex
		if c.Status != Warn || c.Total != 1 || c.Totals["stored"] != 1 ||
			len(re.Items) != 0 || len(re.Stored) != 1 || re.Stored[0].Column != "public.people.phon" {
			t.Fatalf("libc soundex risk: %+v / %+v", c, re)
		}
		return
	}
	assertStoredPhonetics(t, c, b)
	d.exec(t, "CREATE INDEX people_direct ON public.people(soundex(name))")
	c, b = truthTextBrief(t, d)
	assertStoredPhonetics(t, c, b)
	if !slices.Equal(indexRows(c), []string{"public.people_direct/btree"}) {
		t.Fatalf("only a direct phonetic expression should appear as an index: %+v", c)
	}
}

func assertStoredPhonetics(t *testing.T, c Check, b Brief) {
	t.Helper()
	data, err := json.Marshal(b.CollationReindex)
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Total  int                               `json:"stored_total"`
		Stored []struct{ Column, Reason string } `json:"stored"`
	}
	if err := json.Unmarshal(data, &plan); err != nil || len(plan.Stored) != 2 ||
		plan.Total != 2 || c.Status != Warn || c.Totals["stored"] != 2 {
		t.Errorf("missing or incorrect stored phonetic plan: %+v check=%+v err=%v", plan, c, err)
		return
	}
	var names []string
	for _, item := range plan.Stored {
		names = append(names, item.Column)
		if !strings.Contains(strings.ToLower(item.Reason), "recomput") ||
			!strings.Contains(strings.ToLower(item.Reason), "expression") {
			t.Errorf("stored value treated as index repair: %+v", item)
		}
	}
	if !slices.Equal(names, []string{"public.people.meta", "public.people.phon"}) {
		t.Errorf("extension ownership mismatch: %v", names)
	}
	if !strings.Contains(stepIndex(t, b, "reindex_plan").Detail, "public.people.phon") {
		t.Errorf("missing stored-value verification step")
	}
}

type identityDetector interface {
	DetectObserved(context.Context) ([]analyzer.Finding, map[string][]string, error)
}

// Cover all evaluated identities, including checks that now pass.
// No previous target may be treated as evaluated when the default moves.
func TestPG19EvidenceMonitorScope(t *testing.T) {
	d := newDB(t, "")
	now, due := at("2026-12-20"), true
	m := NewMonitor(d.pool, MonitorOptions{Now: func() time.Time { return now },
		Due: func(int, time.Time) bool { return due }})
	detector, ok := any(m).(identityDetector)
	if !ok {
		t.Fatal("the monitor does not pair observations with target-specific identities")
	}
	f, observed, err := detector.DetectObserved(d.ctx)
	if err != nil || len(observed) != 1 {
		t.Fatalf("completed run: observed=%v err=%v", observed, err)
	}
	ids, present := observed[Category]
	if d.major >= 19 {
		if !present || len(ids) != 0 || len(f) != 0 {
			t.Fatalf("current version must retire obsolete targets: %v %+v", observed, f)
		}
	} else {
		requireObserved19(t, d.major, ids)
	}
	for _, wait := range []time.Duration{time.Hour, 25 * time.Hour} {
		now, due = now.Add(wait), false
		f, observed, err = detector.DetectObserved(d.ctx)
		if d.major >= 19 && wait >= monitorInterval {
			ids, seen := observed[Category]
			if err != nil || len(f) != 0 || !seen || len(ids) != 0 || len(observed) != 1 {
				t.Errorf("observed target must retire stale identities: %+v %v %v", f, observed, err)
			}
			continue
		}
		if err != nil || len(observed) != 0 || len(f) != 0 {
			t.Errorf("not evaluated at %s: %+v %v %v", now, f, observed, err)
		}
	}
}

func requireObserved19(t *testing.T, major int, ids []string) {
	t.Helper()
	want := []string{"U1", "U2", "U3", "U4", "U5", "U6", "U7", "pg19_objects", "cluster_settings"}
	if len(ids) != len(want) {
		t.Errorf("observed %d checks, want %d: %v", len(ids), len(want), ids)
	}
	for _, id := range want {
		key := fmt.Sprintf("PostgreSQL %d to 19 via pg_upgrade: %s", major, id)
		if !slices.Contains(ids, key) {
			t.Errorf("missing %s in %v", key, ids)
		}
	}
}
