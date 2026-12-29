//go:build cgo

package sqlast

import (
	"errors"
	"testing"
)

// Tree-only safeguards. Database execution remains owned by the executor.
func TestReaderSafetyTemporalKey(t *testing.T) {
	t.Parallel()
	const head = "ALTER TABLE app.t ADD CONSTRAINT uq UNIQUE (id, "
	refuseAlter(t, head+"valid_at WITHOUT OVERLAPS)", ErrNotPlannable, "WITHOUT OVERLAPS")
	plain := mustParseAlter(t, head+"valid_at)")
	if plain.Kind != AlterAddUnique || len(plain.Columns) != 2 ||
		plain.Columns[0] != "id" || plain.Columns[1] != "valid_at" {
		t.Fatalf("ordinary unique changed: %+v", plain)
	}
}

func TestReaderSafetyCheckEnforced(t *testing.T) {
	t.Parallel()
	const head = "ALTER TABLE app.t ADD CONSTRAINT c CHECK (id IS NOT NULL) "
	for _, suffix := range []string{"NOT ENFORCED", "NOT ENFORCED NOT VALID",
		"NOT VALID NOT ENFORCED", "NO INHERIT NOT VALID"} {
		if err := Check(head+suffix, Rules{}); !errors.Is(err, ErrRejected) {
			t.Errorf("nonstandard enforcement %q admitted: %v", suffix, err)
		}
	}
	if err := Check(head+"NOT VALID", Rules{}); err != nil {
		t.Fatalf("ordinary staged check refused: %v", err)
	}
}
