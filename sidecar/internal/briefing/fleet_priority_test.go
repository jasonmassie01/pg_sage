package briefing

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Pure text over captured counts. Subtests have independent fleets.
// Source read errors are represented by the same BuildDigest inputs as production.
func TestFleetNoteCoverageSurvivesFourNames(t *testing.T) {
	t.Parallel()
	parts := morningFleet(35)
	for i := 0; i < 7; i++ {
		parts[i].digest.Counts.Regressed = 1
		parts[i].digest.Counts.Earlier = 1
	}
	parts[20].digest = BuildDigest(DigestInput{Window: digestWindow,
		OutcomesErr: errors.New("debug details must stay internal")})
	p := &parts[21].digest.Counts
	p.NeedsYou, p.NeedsYouLowerBound = 4, true
	p = &parts[22].digest.Counts
	p.HeldBack, p.HeldBackLowerBound = 6, true
	got := rollupText(parts)
	assertFleetLines(t, got, map[string][]string{
		"store-00": {"regressed"},
		"store-20": {"outcome", "missing"},
		"store-21": {"attention", "incomplete", "at least 4"},
		"store-22": {"held", "incomplete", "at least 6"},
	})
	if strings.Contains(got, "debug details") || strings.Count(got, "store-") != 4 ||
		!strings.Contains(got, "6 more databases") || !strings.Contains(got, "34 verified") ||
		strings.Index(got, "store-00") > strings.Index(got, "store-20") ||
		len(strings.Fields(got)) > 160 {
		t.Errorf("incorrect triage, omitted count or scope: %s", got)
	}
	slices.Reverse(parts)
	if rollupText(parts) != got {
		t.Fatal("note depends on database order")
	}
}

func assertFleetLines(t *testing.T, got string, expected map[string][]string) {
	t.Helper()
	for db, words := range expected {
		found := false
		for _, line := range strings.Split(strings.ToLower(got), "\n") {
			if !strings.Contains(line, db) {
				continue
			}
			found = true
			for _, word := range words {
				found = found && strings.Contains(line, word)
			}
			if found {
				break
			}
		}
		if !found {
			t.Errorf("expected %s beside %v in %q", db, words, got)
		}
	}
}

func TestFleetNoteCoverageBeforeRoutine(t *testing.T) {
	t.Parallel()
	parts := morningFleet(9)
	parts[0].digest.Counts = DigestCounts{Changes: 1, Reverted: 1}
	parts[6].digest.Counts = DigestCounts{HeldBack: 2, HeldBackLowerBound: true}
	parts[7].digest.Counts = DigestCounts{NeedsYou: 3, NeedsYouLowerBound: true}
	parts[8].digest.Gaps = []string{"Work outcomes unavailable"}
	parts[8].digest.Counts = DigestCounts{Incomplete: true}
	note := rollupText(parts)
	if strings.Index(note, "store-08") < 0 || strings.Index(note, "store-08") >
		strings.Index(note, "store-00") || !strings.Contains(note, "1 reverted") {
		t.Fatalf("missing outcome must lead reversal: %s", note)
	}
	assertFleetLines(t, note, map[string][]string{"store-08": {"outcome", "missing"},
		"store-07": {"attention", "at least 3"}, "store-06": {"held", "at least 2"}})
}

func TestFleetNoteSmallLead(t *testing.T) {
	for n := 2; n <= 4; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			parts := morningFleet(n)
			quiet := rollupText(parts)
			lead, _, ok := strings.Cut(quiet, "## store-00")
			if !ok || !strings.Contains(lead, fmt.Sprintf("%d verified", n)) ||
				!strings.Contains(lead, "No review") || strings.Contains(lead, "healthy") {
				t.Fatalf("missing quiet conclusion or section: %s", quiet)
			}
			parts[n-1].digest.Counts = DigestCounts{NeedsYouLowerBound: true, NeedsYou: 11}
			got := rollupText(parts)
			lead, _, ok = strings.Cut(got, "## store-00")
			if !ok || !strings.Contains(lead, parts[n-1].database) ||
				!strings.Contains(lead, "at least 11") ||
				strings.Contains(lead, "No review") || strings.Count(got, "## store-") != n {
				t.Fatalf("priority buried by small digest: %s", got)
			}
			parts[n-1].digest.Counts = DigestCounts{Regressed: 1, Earlier: 1}
			lead, _, _ = strings.Cut(rollupText(parts), "## store-00")
			if !strings.Contains(lead, "1 regressed") {
				t.Fatalf("risk not in lead: %s", lead)
			}
		})
	}
}

func TestFleetNoteBoundsAndSourceGaps(t *testing.T) {
	t.Parallel()
	parts := morningFleet(11)
	parts[2].digest = BuildDigest(DigestInput{Window: digestWindow,
		InboxErr: errors.New("unread"), HeldBackErr: errors.New("missing source")})
	parts[3].digest.Counts.NeedsYou = 2
	parts[3].digest.Counts.HeldBack = 3
	parts[4].digest.Gaps = []string{"Only part of the outcome ledger was available."}
	parts[4].digest.Counts.Incomplete = true
	got := rollupText(parts)
	assertFleetLines(t, got, map[string][]string{
		"store-02": {"attention", "held", "incomplete"},
		"store-04": {"outcome", "partial"},
	})
	if !strings.Contains(got, "at least 2 for you") ||
		!strings.Contains(got, "at least 3 held back") ||
		strings.Contains(got, "at least 0") || strings.Contains(got, "No review") {
		t.Fatalf("missing sources made totals exact: %s", got)
	}
}

func TestFleetNoteScopeAndUnknowns(t *testing.T) {
	t.Parallel()
	parts := morningFleet(6)
	for i := range parts {
		parts[i].digest = Digest{Counts: DigestCounts{Incomplete: true},
			Gaps: []string{"Work outcomes unavailable"}}
	}
	parts[0].database = "north\n## invented"
	got := rollupText(parts)
	if !strings.Contains(got, "unknown") || strings.Contains(got, "0 changes") ||
		strings.Contains(got, "\n## invented") || strings.Contains(got, "0 verified") ||
		!strings.Contains(got, "2 more databases") {
		t.Fatalf("unknown work misrepresented: %s", got)
	}
	parts = morningFleet(2)
	parts[0].digest.Weekly = true
	if got := rollupText(parts); !strings.Contains(got, "Last 7 days") ||
		strings.Contains(got, "No review") || strings.Contains(got, "Across these reports") {
		t.Fatalf("weekly output changed: %s", got)
	}
}

// Small daily sections must keep the source caveat beside each figure.
func TestFleetNotePartialWork(t *testing.T) {
	t.Parallel()
	parts := morningFleet(3)
	partial := &parts[0].digest
	partial.Counts.SavedHours = 1.5
	partial.Gaps = []string{"Only part of the outcome ledger was available."}
	missing := &parts[1].digest
	missing.Counts = DigestCounts{}
	missing.Gaps = []string{"the outcome ledger could not be read"}
	got := rollupText(parts)
	_, after, ok := strings.Cut(got, "## store-00")
	body, _, ended := strings.Cut(after, "## store-01")
	if !ok || !ended || !strings.Contains(strings.ToLower(body), "partial") ||
		!strings.Contains(body, "1 verified") || !strings.Contains(body, "1.5") ||
		!strings.Contains(got, "Work outcomes unknown") || strings.Contains(got, "0 verified") {
		t.Errorf("small section lost work or overstated certainty: %s", got)
	}
}

func TestFleetNoteMissingBeforePartial(t *testing.T) {
	t.Parallel()
	parts := morningFleet(19)
	parts[0].digest.Counts.Regressed = 1
	parts[1].digest.Gaps = []string{"Only part of the outcome ledger was available."}
	parts[2].digest.Counts.NeedsYouLowerBound = true
	parts[3].digest.Counts.HeldBackLowerBound = true
	parts[18].digest = Digest{Gaps: []string{"the outcome ledger could not be read"}}
	got := rollupText(parts)
	assertFleetLines(t, got, map[string][]string{
		"store-00": {"regressed"}, "store-18": {"outcome", "missing"},
		"store-02": {"attention", "incomplete"}, "store-03": {"held", "incomplete"},
	})
	if !strings.Contains(strings.ToLower(got), "partial") ||
		strings.Count(got, "store-") != 4 || !strings.Contains(got, "1 more database") {
		t.Errorf("missing or partial work crowded out: %s", got)
	}
}
