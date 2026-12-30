package upgradecheck

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// Pure value operations. Concurrent database reads are exercised by
// TestPG19ObjectsCancelAndSeparate. This check has no writes or external calls.
func TestPG19ObjectsPartial(t *testing.T) {
	for _, status := range []Status{Block, Unknown} {
		c := Check{ID: "pg19_objects", Title: "Conflicting objects", Status: status,
			Reason: "Inspect the copy.", SQLState: "42P01", Incomplete: true}
		if status == Block {
			c.Total = 1
			c.Rows = []Row{{"kind": "cast", "object": "uuid to bytea"}}
		}
		data, err := json.Marshal(map[string]any{
			"source_major": 18, "target": Target{Major: 19, Method: PGUpgrade}, "pg19_objects": c,
		})
		if err != nil {
			t.Fatal(err)
		}
		var r Report
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
		out := blockerSection(r, ExtensionSection{})
		if !slices.Contains(out.Unknown, c.ID) || out.State != SectionUnknown ||
			strings.Contains(out.Summary, NoBlockersFound) {
			t.Errorf("reported a complete read: %+v", out)
		}
		if (status == Block) != (len(out.Items) == 1 && out.Items[0].Check == c.ID) {
			t.Errorf("wrong confirmed risks for %s: %+v", status, out)
		}
		f := Findings(r)
		if len(f) != 1 || f[0].Detail["sqlstate"] != "42P01" ||
			f[0].Detail["incomplete"] != true || f[0].RecommendedSQL != "" {
			t.Errorf("lost partial read for %s: %+v", status, f)
		}
	}
}
