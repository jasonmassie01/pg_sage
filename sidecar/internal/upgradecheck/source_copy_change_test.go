package upgradecheck

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// Simulate a change between inventories. The real copy drill also interrupts
// a running read on PostgreSQL. No databases are opened by this test.
func TestSourceCopyChangedNames(t *testing.T) {
	for _, tc := range []struct {
		kind, want string
	}{
		{"new", "other"},
		{"removed", "Sib\\nling"},
		{"rename", "other"},
		{"closed", "Sib\\nling"},
		{"recreated", "Sib\\nling"},
		{"template", "Sib\\nling"},
		{"system", ""},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			o, s := copyFixture()
			r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
				x := s
				x.Checks = append([]Check(nil), s.Checks...)
				if q.Expected == (copyServer{}) {
					return x, nil
				}
				if q.Inventory {
					x.Members = changedInventory(tc.kind, x.Members)
					if tc.kind == "system" {
						x.ID.System = "different"
						x.Members = changedInventory("new", x.Members)
					}
					return x, nil
				}
				x.DB = q.DB
				if x.DB.Name == "postgres" {
					x.Checks[2] = Check{ID: "casts", Status: Block, Total: 1}
				}
				return x, nil
			})
			if r.Complete || r.Status != Block || r.Problem == "" || r.Blockers != 1 {
				t.Fatalf("lost opening evidence: %+v", r)
			}
			if !strings.Contains(r.Problem, tc.want) || strings.Contains(r.Problem, "\n") {
				t.Errorf("missing or unquoted change %q in %q", tc.want, r.Problem)
			}
			if tc.kind == "system" {
				checkOriginalInventory(t, r, s)
			} else if _, err := json.Marshal(r); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func checkOriginalInventory(t *testing.T, r CopyReport, s copySnapshot) {
	t.Helper()
	data, err := json.Marshal(r)
	// "other" is the added database, also the start of "otherwise" in advice.
	if err != nil || regexp.MustCompile(`\bother\b`).Match(data) {
		t.Fatalf("wrong server reported %s, %v", data, err)
	}
	var stored CopyReport
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.System != s.ID.System || len(stored.Databases) != len(s.Members) ||
		len(stored.ClosingConflicts) != 0 || stored.Problem != copyDrift {
		t.Fatalf("expected only the opening inventory and drift warning: %s", data)
	}
	for i, m := range s.Members {
		if d := stored.Databases[i]; d.Name != m.Name || d.OID != m.OID {
			t.Errorf("database %d: got %q (%d), want %q (%d)", i, d.Name, d.OID, m.Name, m.OID)
		}
	}
}
