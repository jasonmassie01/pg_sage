package upgradecheck

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func reservedFixture(ids []uint32, names []string, major int) (CopyOptions, copySnapshot) {
	o, s := copyFixture()
	o.SourceMajor = major
	s.ID.Version = major * 10000
	s.DB = s.Members[0]
	o.Database = s.DB.Name
	s.Members = s.Members[:1]
	for i, id := range ids {
		s.Members = append(s.Members, copyDB{OID: id, Name: names[i], Allowed: true})
	}
	return o, s
}

func TestPG19ReservedDatabaseOffline(t *testing.T) {
	for _, mode := range []string{"complete", "mixed", "stop", "closed"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			const original = "First\n\"DB\""
			o, s := reservedFixture([]uint32{5, 16384}, []string{original, "postgres"}, 18)
			s.Members[1].Allowed = mode != "closed"
			r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
				if mode == "stop" {
					return s, context.Canceled
				}
				if q.Inventory {
					return s, nil
				}
				if !q.DB.Allowed {
					t.Fatal("tried to read a closed database")
				}
				part := s
				part.DB, part.Checks = q.DB, slices.Clone(s.Checks)
				if mode == "mixed" && q.DB.OID == 5 {
					part.Checks[2] = Check{ID: "casts", Status: Block, Total: 1,
						Rows: []Row{{"object": "uuid to bytea"}}}
				}
				return part, nil
			})
			complete := mode == "complete" || mode == "mixed"
			locals := 0
			if mode == "mixed" {
				locals = 1
			}
			if r.Status != Block || r.Complete != complete || r.Blockers != locals ||
				len(r.Databases) != 3 || r.Databases[0].BlocksUpgrade ||
				!r.Databases[1].BlocksUpgrade || r.Databases[2].BlocksUpgrade {
				t.Fatalf("wrong %s evidence: %+v", mode, r)
			}
			checkReservedMember(t, r, original, complete)
		})
	}
}

func checkReservedMember(t *testing.T, r CopyReport, name string, complete bool) {
	t.Helper()
	encoded, err := json.Marshal(r)
	var saved CopyReport
	if err != nil || json.Unmarshal(encoded, &saved) != nil || len(saved.Databases) != 3 {
		t.Fatalf("could not recover the inventory: %s", encoded)
	}
	d := saved.Databases[1]
	if d.Name != name || !d.BlocksUpgrade || d.OID != 5 || (d.Gap == "") != complete ||
		(len(d.Checks) == 4) != complete || len(saved.ClosingConflicts) != 0 {
		t.Fatalf("lost member or local observations: %+v", d)
	}
	requireReservedAction(t, saved.Summary(), name)
	if strings.Contains(saved.Summary(), "incomplete") == complete {
		t.Errorf("summary disagrees with scan completeness: %q", saved.Summary())
	}
}

func TestPG19ReservedDatabaseClosing(t *testing.T) {
	t.Parallel()
	o, s := reservedFixture([]uint32{5, 16384}, []string{"postgres", "orders"}, 18)
	for _, wrongServer := range []bool{false, true} {
		r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			part := s
			if !q.Inventory {
				part.DB = q.DB
			} else if q.Expected != (copyServer{}) {
				part.Members = slices.Clone(s.Members)
				part.Members[1].Name, part.Members[2].Name = "original_database", "postgres"
				if wrongServer {
					part.ID.System = "different"
				}
			}
			return part, nil
		})
		if r.Complete || r.Problem == "" || r.Blockers != 0 || len(r.Databases) != 3 ||
			r.Databases[1].Name != "postgres" || r.Databases[1].BlocksUpgrade {
			t.Fatalf("opening inventory changed: %+v", r)
		}
		if wrongServer {
			if r.Status != Unknown || len(r.ClosingConflicts) > 0 ||
				strings.Contains(r.Summary(), "original_database") {
				t.Fatalf("mixed two servers: %+v", r)
			}
			continue
		}
		if r.Status != Block || len(r.ClosingConflicts) != 1 ||
			r.ClosingConflicts[0].Name != "original_database" || r.ClosingConflicts[0].OID != 5 ||
			!r.ClosingConflicts[0].BlocksUpgrade || !strings.Contains(r.Summary(), "incomplete") {
			t.Fatalf("missing closing-only conflict: %+v", r)
		}
		requireReservedAction(t, r.Summary(), "original_database")
	}
}
