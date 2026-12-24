package docscontract

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Read the published guide as an installer would. A single stale reference can
// select a valid but older release even when the checksum and signature match.
// This static documentation contract has no shared state or database calls.
func TestInstallExamplesSelectTheCurrentRelease(t *testing.T) {
	version, err := readReleaseFile(filepath.Join(repoRoot(t), "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	version = strings.TrimSpace(version)
	if !semverPattern.MatchString(version) {
		t.Fatalf("expected a stable release version, got %q", version)
	}
	_, docs := loadMkdocs(t)
	guide := publishedPages(t, docs)["installation.md"]
	for _, prefix := range []string{
		"/releases/download/v",
		"@refs/tags/v",
		`$tag = "v`,
		"ghcr.io/jasonmassie01/pg_sage:",
	} {
		pattern := regexp.MustCompile(regexp.QuoteMeta(prefix) + `([a-zA-Z0-9.-]+)`)
		matches := pattern.FindAllStringSubmatch(guide, -1)
		if len(matches) == 0 {
			t.Errorf("installation.md has no release after %q", prefix)
		}
		for _, match := range matches {
			if match[1] != version {
				t.Errorf("installation.md selects %q, want %q", match[0], prefix+version)
			}
		}
	}
}
