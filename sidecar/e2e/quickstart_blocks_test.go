//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

func quickLaunchBlock(t *testing.T, doc, id string) string {
	t.Helper()
	marker := "<!-- test: " + id + " -->"
	if strings.Count(doc, marker) != 1 {
		t.Fatalf("expected one %q", marker)
	}
	_, tail, _ := strings.Cut(doc, marker)
	_, tail, ok := strings.Cut(tail, "\x60\x60\x60")
	_, tail, line := strings.Cut(tail, "\n")
	body, _, closed := strings.Cut(tail, "\x60\x60\x60")
	if !ok || !line || !closed || strings.TrimSpace(body) == "" {
		t.Fatalf("empty %s command", id)
	}
	return body
}
