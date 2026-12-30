package upgradecheck

import (
	"fmt"
	"strings"
	"testing"
)

// The cross-version SQL limit and observed peer arguments are tested by
// TestPG19InventoryLimitSQL. These presentation cases have no shared state.
func TestPG19InventoryExamples(t *testing.T) {
	t.Parallel()
	for _, n := range []int{51, 1000, 1001} {
		for _, blocksFirst := range []bool{false, true} {
			examplePair(t, n, blocksFirst)
		}
	}
	for _, n := range []int{10, 11, 999, 1000, 1001} {
		f := limitFacts(n)
		_, clean := limitView(t, f)
		last := fmt.Sprintf("trial_%04d", min(n, 1000))
		f.available[last] = []string{"1.1"}
		c, b := limitView(t, f)
		detail := stepIndex(t, b, "extension_path").Detail
		if c.Status != Warn || c.Total != 1 || c.Incomplete != (n > 1000) ||
			!strings.Contains(detail, last) || !strings.Contains(detail, "1.1") ||
			detail == stepIndex(t, clean, "extension_path").Detail || b.Hash == clean.Hash {
			t.Errorf("inventory of %d lost its only version warning: %s", n, detail)
		}
	}
}

func examplePair(t *testing.T, n int, blocksFirst bool) {
	t.Helper()
	f := limitFacts(n)
	last := fmt.Sprintf("trial_%04d", min(n, 1000))
	for i := 1; i <= 50; i++ {
		name := fmt.Sprintf("trial_%04d", i)
		f.available[name] = []string{"1.1"}
		if blocksFirst {
			delete(f.available, name)
		}
	}
	if blocksFirst {
		f.available[last] = []string{"1.1"}
	} else {
		delete(f.available, last)
	}
	c, b := limitView(t, f)
	if c.Status != Block || c.Total != 51 || len(c.Rows) != 50 || c.Incomplete != (n > 1000) {
		t.Fatalf("lost U2 total or severity at %d: %s, %d, %d", n, c.Status, c.Total, len(c.Rows))
	}
	exampleFinding(t, c, last, blocksFirst)
	exampleDetail(t, b, n, last, blocksFirst)
	_, again := limitView(t, f)
	if b.Hash == "" || b.Hash != again.Hash {
		t.Errorf("repeat changed brief with same data at %d", n)
	}
}

func exampleFinding(t *testing.T, c Check, last string, blocksFirst bool) {
	t.Helper()
	out := Findings(limitReport(c))
	if len(out) != 1 || out[0].Severity != "warning" || out[0].Detail["total"] != 51 {
		t.Fatalf("expected one blocker finding for 51 problems")
	}
	rows, ok := out[0].Detail["rows"].([]any)
	if !ok || len(rows) != len(c.Rows) {
		t.Fatalf("expected a row for each displayed example, got %d", len(rows))
	}
	seen := map[string]bool{}
	for i, r := range c.Rows {
		name := r["extension"]
		sample, ok := rows[i].(map[string]any)
		want := "offers 1.1"
		if blocksFirst != (name == last) {
			want = "not available"
		}
		if !ok || seen[name] || name == "" || r["target"] != want ||
			sample["extension"] != name || sample["target"] != want {
			t.Fatalf("repeated or inconsistent evidence %v and %v", r, sample)
		}
		seen[name] = true
	}
	if !seen[last] || !seen["trial_0001"] {
		t.Errorf("U2 and finding need both types of problem including %s", last)
	}
}

func exampleDetail(t *testing.T, b Brief, n int, last string, blocksFirst bool) {
	t.Helper()
	m := min(n, 1000)
	detail := stepIndex(t, b, "extension_path").Detail
	// Count entry headers. A step can repeat a name when describing its SQL.
	if strings.Count(detail, last+" 1.0: ") != 1 ||
		strings.Count(detail, "trial_0001 1.0: ") != 1 ||
		strings.Count(detail, " 1.0: ") != 10 ||
		!strings.Contains(detail, fmt.Sprintf("%d more", m-10)) {
		t.Errorf("expected ten names covering both problems: %s", detail)
	}
	items := b.ExtensionPath.Items
	if len(items) != m || items[0].Extension != "trial_0001" || items[m-1].Extension != last ||
		items[0].Blocker != blocksFirst || items[m-1].Blocker == blocksFirst {
		t.Fatalf("sampling changed full inventory with %d observed names", m)
	}
}
