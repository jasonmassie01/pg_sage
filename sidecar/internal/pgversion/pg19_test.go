package pgversion

import (
	"testing"
	"time"
)

// No live database needed for dated community and provider publication facts.
// The tables are immutable. Parallel tests exercise simultaneous readers.
func TestPG19CommunityWindowAndProviderLimits(t *testing.T) {
	t.Parallel()
	w, found := Support(Community, 19)
	if !found || w.Provider != Community || w.Major != 19 || w.End != "2031-11-19" ||
		w.Source != "https://www.postgresql.org/support/versioning/" {
		t.Fatalf("PG19 community window = %+v (known %v)", w, found)
	}
	read, err := time.Parse(time.DateOnly, w.Read)
	if err != nil || read.Before(day("2026-11-19")) {
		t.Fatalf("PG19 needs a dated post-release calendar, got %q", w.Read)
	}
	for _, provider := range []string{RDS, Aurora, "azure", "cloud-sql", "neon", ""} {
		got, ok := Support(provider, 19)
		if ok || got.End != "" {
			t.Fatalf("PG19 from %q inherited a date without evidence: %+v", provider, got)
		}
	}
	for _, provider := range []string{RDS, Aurora} {
		got, ok := Support(provider, 18)
		if !ok || got.End != "2031-02-28" {
			t.Fatalf("PG18 calendar for %s changed: %+v", provider, got)
		}
	}
}

func TestPG19CommunityWarningWindow(t *testing.T) {
	t.Parallel()
	end := day("2031-11-19")
	before := end.Add(-90 * 24 * time.Hour)
	if NearEOL(19, before.Add(-time.Second)) || !NearEOL(19, before) ||
		!NearEOL(19, end.AddDate(0, 0, 1)) {
		t.Fatal("PG19 must start warning exactly 90 days before 2031-11-19")
	}
	for _, version := range []int{-1, 0, 20} {
		if NearEOL(version, day("2040-01-01")) {
			t.Errorf("cannot assign an end date to unknown PG%d", version)
		}
	}
}
