package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func encodingBlocker() Check {
	return Check{ID: "shared_objects", Status: Block, Total: 1,
		Rows:   []Row{{"kind": "encoding", "object": "16398"}},
		Totals: map[string]int{"encoding": 1},
		Reason: "Plan a dump and restore for databases using MULE_INTERNAL."}
}

// An independent shared observation survives a rejected inventory only when
// the opening identity was verified. No unreadable member is ever traversed.
func TestCopyEncodingOpening(t *testing.T) {
	for _, bad := range []string{"none", "name", "version", "oid", "closed", "system", "start"} {
		t.Run(bad, func(t *testing.T) {
			t.Parallel()
			o, s := copyFixture()
			s.Members = nil
			s.Shared = []Check{encodingBlocker()}
			switch bad {
			case "name":
				s.DB.Name = "other"
			case "version":
				s.ID.Version = 170003
			case "oid":
				s.DB.OID = 0
			case "closed":
				s.DB.Allowed = false
			case "system":
				s.ID.System = ""
			case "start":
				s.ID.Started = 0
			}
			calls := 0
			r := buildRunbook(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
				calls++
				if !q.Inventory || !q.Runbook || q.DB.Name != o.Database {
					t.Fatal("unexpected traversal after an unreadable opening inventory")
				}
				return s, errors.New("private_fixture_detail")
			})
			if calls != 1 || r.Complete || r.Local.Complete || r.Local.Problem == "" ||
				len(r.Local.Databases) != 0 || len(r.Text) != 0 || r.Local.Status != Unknown {
				t.Fatalf("unsafe or silent inventory gap after %d calls: %+v", calls, r)
			}
			if bad == "none" {
				requireEncodingBlocker(t, r)
			} else if r.Status != Unknown || len(r.Shared) != 0 {
				t.Fatalf("accepted evidence without a verified %s: %+v", bad, r)
			}
		})
	}
}

func requireEncodingBlocker(t *testing.T, r Runbook) {
	t.Helper()
	if r.Status != Block || r.Complete || len(r.Shared) == 0 ||
		r.Shared[0].ID != "shared_objects" || r.Shared[0].Status != Block ||
		r.Shared[0].Totals["encoding"] != 1 || len(r.Shared[0].Rows) != 1 ||
		r.Shared[0].Rows[0]["object"] != "16398" || r.Shared[0].Rows[0]["kind"] != "encoding" ||
		!strings.Contains(r.Shared[0].Reason, "MULE_INTERNAL") ||
		!strings.Contains(r.Summary, "incomplete") {
		t.Fatalf("lost the verified MULE refusal or implied complete coverage: %+v", r)
	}
	wire, err := json.Marshal(r)
	if err != nil || strings.Contains(string(wire), "private_fixture_detail") {
		t.Fatal("expected a serializable report without raw diagnostics")
	}
}
