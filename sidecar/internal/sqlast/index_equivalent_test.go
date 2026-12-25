//go:build cgo

package sqlast

import "testing"

func TestIndexEquivalentForAdvice(t *testing.T) {
	a := "CREATE INDEX ON app.items (id)"
	for b, want := range map[string]bool{
		"CREATE INDEX other ON app.items USING btree (id)": true,
		"CREATE INDEX ON app.items (id) WHERE id>0":        false,
		"CREATE INDEX ON app.items (id DESC)":              false,
		"CREATE UNIQUE INDEX ON app.items (id)":            false,
		"CREATE INDEX ON other.items (id)":                 false,
		"":                                                 false,
	} {
		if IndexEquivalentForAdvice(a, b) != want {
			t.Errorf("compare to %q", b)
		}
	}
	if SameIndex(a, "CREATE INDEX other ON app.items (id)") {
		t.Fatal("advice equivalence loosened identity-bound admission")
	}
}
