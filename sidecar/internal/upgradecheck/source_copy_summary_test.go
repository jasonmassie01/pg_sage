package upgradecheck

import (
	"strings"
	"testing"
)

// Pure formatting. The command rehearsal exercises real names and totals.
func TestSourceCopyFirstAction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, name, object, action string }{
		{"database_defaults", "standard_conforming_strings", "sibling", "default"},
		{"routine_settings", "escape_string_warning", "public.other(integer)", "routine"},
		{"casts", "", "uuid to bytea", "cast"},
		{"network_keys", "", "public.network", "inet_ops"},
	} {
		c := Check{ID: tc.id, Status: Block, Total: 1, Rows: []Row{{"name": tc.name, "object": tc.object}}}
		r := CopyReport{Complete: true, Blockers: 1, Status: Block,
			Databases: []CopyDatabase{{Name: "sibling", Checks: []Check{c}}}}
		line := r.Summary()
		for _, term := range []string{tc.object, tc.action, tc.name, "sibling", "pg_upgrade"} {
			if !strings.Contains(line, term) || strings.Contains(line, "1 findings") {
				t.Errorf("missing %q or wrong singular: %q", term, line)
			}
		}
		r.Complete = false
		if !strings.Contains(r.Summary(), "incomplete") {
			t.Errorf("hid gap: %s", r.Summary())
		}
	}
}
