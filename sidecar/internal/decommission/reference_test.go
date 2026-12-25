package decommission

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func referenceOnly(t *testing.T, root, file string) bool {
	t.Helper()
	if file != "sidecar/internal/api/route_summaries.tsv" && file != "docs/api.md" {
		return false
	}
	data, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		t.Fatal(err)
	}
	return validRetirementRows(file, string(data))
}

// Only the three registered retirement routes can appear in a reference.
// Even on those lines a second reference outside the path is forbidden.
func validRetirementRows(file, data string) bool {
	pattern := regexp.MustCompile("(?i)" + legacyNamePattern)
	paths := map[string]bool{
		"GET /api/v1/agentdb/decommission":                     true,
		"POST /api/v1/agentdb/decommission/ack":                true,
		"POST /api/v1/agentdb/decommission/drop-legacy-tables": true,
	}
	for _, line := range strings.Split(data, "\n") {
		if !pattern.MatchString(line) {
			continue
		}
		sep := "\t"
		if file == "docs/api.md" {
			if !strings.HasPrefix(line, "| `") {
				return false
			}
			line, sep = strings.TrimPrefix(line, "| `"), "` | "
		}
		route, summary, ok := strings.Cut(line, sep)
		if !ok || !paths[route] || pattern.MatchString(summary) {
			return false
		}
		delete(paths, route)
	}
	return len(paths) == 0
}

func TestRetirementReferenceRequiresOnlyKnownRoutes(t *testing.T) {
	t.Parallel()
	const rows = "GET /api/v1/agentdb/decommission\tCheck\n" +
		"POST /api/v1/agentdb/decommission/ack\tAccept\n" +
		"POST /api/v1/agentdb/decommission/drop-legacy-tables\tRemove\n"
	for _, v := range []struct {
		body string
		want bool
	}{
		{rows, true}, {"", false}, {rows + rows, false}, {rows + "agt_", false},
		{strings.Replace(rows, "Check", "AgentDB", 1), false},
		{strings.Replace(rows, "ack", "new", 1), false},
	} {
		if got := validRetirementRows("routes.tsv", v.body); got != v.want {
			t.Errorf("%q got %t", v.body, got)
		}
	}
}
