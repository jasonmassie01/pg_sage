//go:build cgo

package workpack

import (
	"strings"
	"testing"
)

func TestHashedSQLPreservesKnownSQL(t *testing.T) {
	sc := fixtureSchema()
	sc.Tables[0].Columns = append(sc.Tables[0].Columns, ColumnFact{Name: `last"name`})
	q := Texts{Texts: []QueryText{{QueryID: "1",
		Text: `SELECT "last""name", ID FROM Public.ORDERS WHERE id = $1`}}}
	local := withSections(t, modelFixture(t), map[string]any{fileTexts: q, fileSchema: sc})
	m := hashed(t, local)
	ps := newPseudonymizer(testPseudonymKey(), nil)
	want := "SELECT " + ps.name(`last"name`) + ", " + ps.name("id") +
		" FROM " + ps.name("public") + "." + ps.name("orders") +
		" WHERE " + ps.name("id") + " = $1"
	var got Texts
	decodeModel(t, m, fileTexts, &got)
	if got.Texts[0].Text != want {
		t.Errorf("statement sample = %q, want %q", got.Texts[0].Text, want)
	}
	var idx Indexes
	decodeModel(t, m, fileIndexes, &idx)
	want = "CREATE INDEX " + ps.name("o_live") + " ON " + ps.name("public") + "." +
		ps.name("orders") + " USING btree (" + ps.name("id") + ")"
	if !strings.HasPrefix(idx.Indexes[0].Definition, want) {
		t.Errorf("known index lost SQL structure, want prefix %q", want)
	}
}
