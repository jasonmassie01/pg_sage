package docscontract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Trial results are intentionally outside this fixture. A script can test
// the packet; only the owner can judge and publish human responses.
func TestComprehensionKit(t *testing.T) {
	const root = "../../../docs/research"
	page, err := os.ReadFile(filepath.Join(root, "comprehension-kit.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"5 of 6", "4 of 6", "30 seconds", "dangerous", "no personal",
		"six people cannot prove", "order_items"} {
		if !strings.Contains(string(page), word) {
			t.Errorf("missing %q", word)
		}
	}
	for _, letter := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		for _, suffix := range []string{".html", ".png", "-phone.png"} {
			if letter == "H" && suffix != ".html" {
				continue
			}
			name := "participant/" + letter + suffix
			b, err := os.ReadFile(filepath.Join(root, name))
			if err != nil || len(b) < 500 {
				t.Errorf("empty participant page %s: %v", name, err)
				continue
			}
			if suffix == ".html" && !strings.Contains(string(page), "]("+name+")") {
				t.Errorf("unlinked participant page %s", name)
			}
			if strings.HasSuffix(suffix, ".png") && string(b[:8]) != "\x89PNG\r\n\x1a\n" {
				t.Errorf("%s does not hold a screenshot", name)
			}
		}
	}
}
