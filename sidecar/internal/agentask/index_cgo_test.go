//go:build cgo

package agentask

import (
	"errors"
	"testing"
)

func TestRebuildSimpleIndexIdea(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{"", "DROP TABLE t", "CREATE INDEX ON t (f(col))",
		"CREATE INDEX ON t (col); DROP TABLE t", "CREATE UNIQUE INDEX ON t (x)",
		"CREATE INDEX ON t (x) WHERE x IS NOT NULL", "CREATE INDEX ON t (x DESC)",
		"CREATE INDEX ON t (x) INCLUDE(y)", "CREATE INDEX ON t USING hash (x)"} {
		if _, err := Parse(sql); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %q: %v", sql, err)
		}
	}
	spec, err := Parse(`CREATE INDEX ON "Orders" ("A", b)`)
	if err != nil || spec.Table != "Orders" || len(spec.Columns) != 2 || spec.Columns[1] != "b" {
		t.Fatalf("%+v %v", spec, err)
	}
	spec.Schema = "store"
	first := spec.Render()
	if first != spec.Render() || first.SQL == "" || first.Undo == "" || first.Target != "store.Orders" {
		t.Fatalf("non-repeatable index: %+v", first)
	}
}
