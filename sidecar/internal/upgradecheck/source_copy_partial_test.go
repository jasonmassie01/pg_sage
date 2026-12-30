package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A stream error must discard the prefix. It is different from failure to
// roll back after receipt of a complete and validated read-only inventory.
type brokenInventory struct {
	pgx.Tx
}

func (b brokenInventory) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := b.Tx.Query(ctx, sql, args...)
	return brokenRows{rows}, err
}

type brokenRows struct{ pgx.Rows }

func (b brokenRows) Err() error {
	return errors.Join(b.Rows.Err(), context.Canceled)
}

func TestSourceCopyIncompleteStream(t *testing.T) {
	tx := databaseStateSnapshot(t)
	// Use only the shared catalog columns to exercise the row stream here.
	found, err := readCopyMembers(t.Context(), brokenInventory{tx}, 18)
	if !errors.Is(err, context.Canceled) || len(found) > 0 {
		t.Errorf("partial stream returned %d members and %v", len(found), err)
	}
}

func TestSourceCopyOpeningCleanup(t *testing.T) {
	for _, kind := range []error{context.Canceled, errors.New("fixture_rollback")} {
		o, s := copyFixture()
		s.Members[0].Allowed = false
		n := 0
		r := surveyCopy(t.Context(), o, func(context.Context, copyRequest) (copySnapshot, error) {
			n++
			return s, kind
		})
		if n != 1 || r.Complete || r.Status != Block || r.Required != 3 ||
			r.Problem == "" || !strings.Contains(r.Summary(), "template1") ||
			strings.Contains(r.Problem, "fixture_rollback") {
			t.Errorf("lost confirmed evidence or continued after cleanup error: %+v", r)
		}
	}
}

func TestSourceCopyClosingConflict(t *testing.T) {
	for _, kind := range []string{"closed", "new", "different", "oversize", "cleanup"} {
		o, s := copyFixture()
		r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
			part := s
			part.DB = q.DB
			if q.Expected == (copyServer{}) {
				return s, nil
			}
			if !q.Inventory {
				return part, nil
			}
			return differentClosing(part, kind)
		})
		encoded, err := json.Marshal(r)
		var obj struct {
			Conflicts []CopyDatabase `json:"closing_conflicts"`
		}
		if err != nil || json.Unmarshal(encoded, &obj) != nil || r.Complete ||
			r.Problem == "" || r.Blockers != 0 || r.Required != 3 {
			t.Fatalf("%s: closing evidence damaged %s", kind, encoded)
		}
		if kind == "different" {
			if r.Status != Unknown || strings.Contains(string(encoded), "new_one") {
				t.Error("reported a database observed on another server")
			}
			continue
		}
		name := "new_one"
		if kind == "closed" || kind == "cleanup" {
			name = s.Members[0].Name
		}
		if r.Status != Block || len(obj.Conflicts) != 1 || obj.Conflicts[0].Name != name ||
			!obj.Conflicts[0].BlocksUpgrade || !strings.Contains(r.Summary(), name) ||
			!strings.Contains(r.Problem, name) || r.Databases[0].BlocksUpgrade {
			t.Errorf("%s: missing or misdated conflict for %q, got %s", kind, name, r.Problem)
		}
	}
}

func differentClosing(part copySnapshot, kind string) (copySnapshot, error) {
	part.Members = slices.Clone(part.Members)
	switch kind {
	case "closed", "cleanup":
		part.Members[0].Allowed = false
		if kind == "cleanup" {
			return part, context.Canceled
		}
	default:
		if kind == "oversize" {
			for i := len(part.Members); i < maxCopyDatabases; i++ {
				d := copyDB{uint32(20000 + i), fmt.Sprint(i), true, false}
				part.Members = append(part.Members, d)
			}
		}
		part.Members = append(part.Members, copyDB{OID: 31000, Name: "new_one"})
		if kind == "different" {
			part.ID.System = "other"
		}
	}
	return part, nil
}

func TestSourceCopyUnseenChecks(t *testing.T) {
	o, s := copyFixture()
	r := surveyCopy(t.Context(), o, func(_ context.Context, q copyRequest) (copySnapshot, error) {
		if q.Inventory {
			return s, nil
		}
		part := s
		part.DB = q.DB
		part.Checks = s.Checks[:2]
		return part, context.Canceled
	})
	if r.Status != Unknown || r.Complete || len(r.Databases) != 3 {
		t.Fatalf("unexpected verdict: %+v", r)
	}
	for i, d := range r.Databases {
		for j, c := range s.Checks {
			if strings.Contains(d.Gap, c.ID) != (i > 0 || j >= 2) {
				t.Errorf("member %d, lost or misplaced %s in %q", i, c.ID, d.Gap)
			}
		}
	}
}

func TestSourceCopyEmptyPrefix(t *testing.T) {
	tx := databaseStateSnapshot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cut := &copyInterruptTx{Tx: tx, stop: 2, cancel: cancel}
	got, err := ReadCopyChecks(ctx, cut, 18)
	if !errors.Is(err, context.Canceled) || len(got) != 2 ||
		got[0].Status != Pass || got[1].Status != Pass || cut.attempts != 2 {
		t.Fatalf("empty readings dropped after cancellation: %v %v", got, err)
	}
}

func TestPG19DatabaseStateRecorded(t *testing.T) {
	q := databaseStateProjection{Tx: databaseStateSnapshot(t), ids: []uint32{17005},
		name: "shop", open: true}
	for _, needle := range []string{"datconnlimit", "pg_catalog.pg_cast", "no_failure"} {
		c := objects19(t.Context(), missingCatalog{q, needle}, stateInput19())
		data, err := json.Marshal(c)
		var result struct {
			Confirmed bool `json:"database_state_checked"`
		}
		if err != nil || json.Unmarshal(data, &result) != nil ||
			result.Confirmed != (needle != "datconnlimit") {
			t.Errorf("%s: evidence marker disagrees with completed reads: %s", needle, data)
		}
	}
}

func TestSourceCopyActions(t *testing.T) {
	steps := copyProbes()
	for _, need := range []string{"depend", "source copy", "target", "native"} {
		if !strings.Contains(steps[2].risk.action, need) {
			t.Errorf("missing cast step %q in %q", need, steps[2].risk.action)
		}
	}
	if steps[3].risk.action != network19Action {
		t.Errorf("network guidance differs: %q", steps[3].risk.action)
	}
}
