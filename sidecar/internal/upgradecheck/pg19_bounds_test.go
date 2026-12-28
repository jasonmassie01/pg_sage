package upgradecheck

import (
	"strings"
	"testing"
)

// Extension versions are opaque labels. Presence alone never establishes
// a valid path, its ordering relative to cutover, or the SQL to take it.
func TestPG19BoundsVersionDoesNotProveUpdatePath(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"1.0", "3.0", "preview"} {
		f := briefFacts{installed: []extension{{"demo", "2.0"}},
			available: map[string][]string{"demo": {version}}}
		u2 := compareExtensions(f.installed, f.available)
		u2.ID = "U2"
		if u2.Status != Warn || !u2.Incomplete || u2.Total != 1 ||
			!strings.Contains(strings.ToLower(u2.Reason), "verify") ||
			!strings.Contains(strings.ToLower(u2.Reason), "update path") {
			t.Errorf("unverified path at %s: %+v", version, u2)
		}
		b := newBrief(truthReport(u2, PGUpgrade), f, BriefOptions{})
		if len(b.ExtensionPath.Items) != 1 || b.ExtensionPath.State != SectionUnknown ||
			b.Blockers.State != SectionUnknown {
			t.Errorf("missing update path was treated as known: %+v %+v", b.ExtensionPath, b.Blockers)
			continue
		}
		item := b.ExtensionPath.Items[0]
		path := strings.ToLower(item.Path)
		if len(item.TargetVersions) != 1 || item.TargetVersions[0] != version ||
			!strings.Contains(path, "verify") || !strings.Contains(path, "update path") ||
			strings.Contains(path, "update after") || strings.Contains(path, "alter extension demo") ||
			strings.Contains(stepIndex(t, b, "post_upgrade").Detail, "ALTER EXTENSION") {
			t.Errorf("version %q is not a verified update command: %+v", version, item)
		}
	}
}
