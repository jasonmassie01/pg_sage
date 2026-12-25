package api

import (
	"encoding/json"
	"github.com/pg-sage/sidecar/internal/upgradecheck"
	"strings"
	"testing"
)

// Existing integration and concurrency suites cover the underlying readers.
// Pin the requested registration name separately from current_database().
func TestInteractiveReadOnlyCheckReceipts(t *testing.T) {
	f := &fakeBrief{brief: upgradecheck.Brief{Database: "physical_db"}}
	code, body, h := getBrief(t, briefDeps(f), "prod", "")
	var receipt struct {
		Database  string
		Requested string `json:"requested_database"`
		Newest    int    `json:"newest_major"`
	}
	if code != 200 || !strings.Contains(h.Get("Cache-Control"), "no-store") ||
		json.Unmarshal([]byte(body), &receipt) != nil || receipt.Requested != "prod" ||
		receipt.Database != "physical_db" || receipt.Newest < 18 {
		t.Fatalf("brief %d %s", code, body)
	}
	code, _, _ = getBrief(t, briefDeps(f), "prod", "target_major=17&target_major=18")
	if code != 400 || f.builds != 1 {
		t.Fatalf("ambiguous version: %d, builds %d", code, f.builds)
	}
	rec := postLint(t, migrationLintHandler(lintDeps(&lintCatalog{}, 30)), testViewerUser(),
		`{"database":"prod","sql":"SELCT 1"}`)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") ||
		!strings.Contains(rec.Body.String(), `"requested_database":"prod"`) {
		t.Fatalf("migration %d %s", rec.Code, rec.Body)
	}
}
