package docscontract

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var draftMarker = regexp.MustCompile(`(?i)\b(draft|not for publication)\b`)

func unpublished(body string) bool {
	lines := strings.SplitN(body, "\n", 11)
	return draftMarker.MatchString(strings.Join(lines[:min(len(lines), 10)], "\n"))
}

func TestPublicationMarkers(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{"", false}, {"# Drafting policy", false}, {"<!-- DRAFT -->", true},
		{strings.Repeat("\n", 9) + "Not for publication", true},
		{strings.Repeat("\n", 10) + "DRAFT", false},
	} {
		if got := unpublished(tc.body); got != tc.want {
			t.Errorf("%q unpublished=%v", tc.body, got)
		}
	}
}

func TestPublishedPagesAreNotDrafts(t *testing.T) {
	cfg, docs := loadMkdocs(t)
	pages, err := docsPages(docs)
	if err != nil || len(pages) == 0 {
		t.Fatalf("list docs: %d pages, %v", len(pages), err)
	}
	nav := navSet(t, cfg)
	for _, page := range pages {
		if gitignoreMatch(cfg.ExcludeDocs, page) {
			if nav[page] {
				t.Errorf("excluded page in navigation: %s", page)
			}
			continue
		}
		raw, err := os.ReadFile(filepath.Join(docs, page))
		if err != nil {
			t.Fatal(err)
		}
		if unpublished(string(raw)) {
			t.Errorf("unpublished page in site: %s", page)
		}
	}
}
