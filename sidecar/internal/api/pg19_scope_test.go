package api

import (
	"net/http"
	"slices"
	"testing"
)

// The transport never dials a real pool. Exercise both route adapters with
// different source and member providers, including failure before discovery.
// TestPG19ScopeMemberOnly exercises the actual target catalog separately.
func TestPG19ScopeComparisonProviders(t *testing.T) {
	for _, brief := range []bool{false, true} {
		var queried []string
		provider := func(db string) string {
			queried = append(queried, db)
			if db == "prod" {
				return "self-managed"
			}
			return "azure"
		}
		call := func(target string) int {
			args := "target_major=18&target_database=" + target
			if brief {
				d := briefDeps(&fakeBrief{})
				d.provider = provider
				code, _, _ := getBrief(t, d, "prod", args)
				return code
			}
			d := upgradeDeps(&fakeUpgrade{})
			d.provider = provider
			code, _ := getUpgrade(t, d, "database=prod&"+args)
			return code
		}
		if code := call("pg18"); code != http.StatusOK ||
			!slices.Equal(queried, []string{"prod", "pg18"}) {
			t.Errorf("brief=%v provider provenance lost: %d, %v", brief, code, queried)
		}
		queried = nil
		if code := call("unknown"); code != http.StatusNotFound || slices.Contains(queried, "unknown") {
			t.Errorf("brief=%v accessed an unknown comparison provider: %d, %v", brief, code, queried)
		}
	}
}
