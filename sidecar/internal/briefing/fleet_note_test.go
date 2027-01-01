package briefing

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Pure text over stored observations. There is no delivery, shared state,
// database or concurrent writer here. The small rollup has separate coverage.
func morningFleet(n int) []rollupPart {
	parts := make([]rollupPart, n)
	for i := range parts {
		name := fmt.Sprintf("store-%02d", i)
		parts[i] = rollupPart{database: name, digest: Digest{Database: name,
			Headline: "One verified change",
			Counts:   DigestCounts{Changes: 1, Verified: 1}}}
	}
	return parts
}

func TestFleetNoteLeadsWithRegressions(t *testing.T) {
	parts := morningFleet(48)
	parts[47].digest.Counts.Regressed = 1
	parts[41].digest.Counts.RecoveryReview = 1
	parts[33].digest.Counts.NeedsYou = 2
	parts[33].digest.Counts.NeedsYouLowerBound = true
	parts[13].digest.Gaps = []string{"Outcomes unavailable"}
	got := rollupText(parts)
	for _, want := range []string{"48 databases", "store-47", "store-41", "store-33",
		"store-13", "incomplete", "at least 2", "48 verified"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if n := len(strings.Fields(got)); n > 160 || strings.Index(got, "store-47") > 180 {
		t.Errorf("first risk buried, %d words", n)
	}
	if parts[0].database != "store-00" {
		t.Fatal("changed input order")
	}
	slices.Reverse(parts)
	if rollupText(parts) != got {
		t.Error("depends on iteration order")
	}
}

func TestFleetNoteNamesOmissions(t *testing.T) {
	parts := morningFleet(9)
	for i := range parts {
		parts[i].digest.Counts.Regressed = 1
	}
	got := rollupText(parts)
	if !strings.Contains(got, "9 regressed") || !strings.Contains(got, "5 more") ||
		strings.Count(got, "store-") != 4 {
		t.Errorf("not clear how many regressions remain: %.240s", got)
	}
}

func TestFleetNoteQualifiesGapsAndBounds(t *testing.T) {
	parts := morningFleet(5)
	parts[1].digest = Digest{Counts: DigestCounts{Incomplete: true, NeedsYouLowerBound: true}}
	parts[3].digest = Digest{Counts: DigestCounts{HeldBack: 3, HeldBackLowerBound: true}}
	got := rollupText(parts)
	if strings.Contains(got, "Nothing changed") || !strings.Contains(got, "incomplete") ||
		!strings.Contains(got, "at least 3") || !strings.Contains(got, "store-01") {
		t.Errorf("missing uncertainty: %.260s", got)
	}
	parts[1].database = ""
	if !strings.Contains(rollupText(parts), "(unnamed database)") {
		t.Error("blank label")
	}
	if empty := rollupText(nil); !strings.Contains(empty, "0 databases") {
		t.Errorf("empty report: %q", empty)
	}
}

func TestFleetNoteKeepsWorkBesideDatabase(t *testing.T) {
	parts := morningFleet(7)
	for i := range parts {
		parts[i].digest.Counts.Incomplete = true
	}
	parts[6].digest.Counts.NeedsYou = 3
	parts[6].digest.Counts.NeedsYouLowerBound = true
	got := rollupText(parts)
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "store-06") && strings.Contains(line, "at least 3") &&
			strings.Contains(line, "incomplete") {
			return
		}
	}
	t.Errorf("known tasks buried by missing data: %.210s", got)
}
