package upgradecheck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// No connection to a closed database. Keep distinct reasons for the
// vendor's database-state blocker and the four local catalog checks.
func TestSourceCopyClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed bool
		block   bool
	}{
		{"archive", false, true}, {"template0", true, true}, {"template0", false, false},
	} {
		o, s := copyFixture()
		s.Members[2].Name = tc.name
		s.Members[2].Allowed = tc.allowed
		visited := false
		r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			if q.Inventory {
				return s, nil
			}
			if q.DB.Name == tc.name {
				visited = true
			}
			part := s
			part.DB = q.DB
			return part, nil
		})
		encoded, err := json.Marshal(r)
		if err != nil || r.Complete || visited || r.Blockers != 0 || (r.Status == Block) != tc.block {
			t.Errorf("database %q escaped eligibility check: %s, visited %t", tc.name, encoded, visited)
		}
		if tc.block && (!strings.Contains(r.Summary(), tc.name) ||
			!strings.Contains(r.Summary(), "pg_upgrade") ||
			!strings.Contains(string(encoded), `"blocks_upgrade":true`)) {
			t.Errorf("missing database and outcome: %q", r.Summary())
		}
	}
}

func TestSourceCopyKnownBeforeInterruption(t *testing.T) {
	o, s := copyFixture()
	s.Members[2] = copyDB{OID: 16398, Name: "hold", Allowed: false}
	n := 0
	r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
		n++
		if q.Inventory {
			return s, nil
		}
		return copySnapshot{}, context.Canceled
	})
	if n != 2 || r.Complete || r.Status != Block || r.Problem == "" ||
		!strings.Contains(r.Summary(), "hold") || r.Databases[2].Gap == "" {
		t.Errorf("lost known refusal after %d reads: %+v", n, r)
	}
}
