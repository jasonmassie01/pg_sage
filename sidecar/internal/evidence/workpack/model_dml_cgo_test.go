//go:build cgo

package workpack

import (
	"strings"
	"testing"
)

// Exercise the same redaction and aliasing order as an actual hashed model pack.
func TestHashedSQLPreservesStatementStructure(t *testing.T) {
	q := Texts{Texts: []QueryText{
		{QueryID: "1", Text: "UPDATE public.orders SET state=$1 WHERE id=$2"},
		{QueryID: "2", Text: "SELECT name FROM orders"},
	}}
	local := withSections(t, modelFixture(t), map[string]any{fileTexts: q})
	var out Texts
	decodeModel(t, hashed(t, local), fileTexts, &out)
	alias := newPseudonymizer(testPseudonymKey(), nil).name
	want := []string{
		"UPDATE " + alias("public") + "." + alias("orders") + " SET " + alias("state") +
			"=$1 WHERE " + alias("id") + "=$2",
		"SELECT ? FROM " + alias("orders"),
	}
	if len(out.Texts) != len(want) {
		t.Fatalf("got %d statements, want %d", len(out.Texts), len(want))
	}
	for i, q := range out.Texts {
		if q.Text != want[i] {
			t.Errorf("statement %d got %q, want %q", i, q.Text, want[i])
		}
	}
}

func TestHashedSQLChecksDMLRoles(t *testing.T) {
	for _, tt := range []struct{ name, sql, want string }{
		{"keyword names", "UPDATE set AS update SET set=update.name WHERE update.id=$1",
			"UPDATE ? AS ? SET ?=?.? WHERE ?.?=$1"},
		{"quoted and comments", "/* secret */ UPDATE \"π\" SET /* set */ \"set\"='private'",
			"UPDATE ? SET ?='?'"},
		{"join", "UPDATE orders SET state=$1 FROM oldrows JOIN owners ON oldrows.id=owners.id",
			"UPDATE ? SET ?=$1 FROM ? ? ? ON ?.?=?.?"},
		{"insert", "INSERT INTO orders SELECT name FROM customers",
			"INSERT INTO ? SELECT ? FROM ?"},
		{"delete", "DELETE FROM orders WHERE name=$1", "DELETE FROM ? WHERE ?=$1"},
		{"unknown roles", "SELECT update, set, insert, delete FROM lost",
			"SELECT ?, ?, ?, ? FROM ?"},
		{"parse error", "UPDATE lost SET owner=", "? ? ? ?="},
		{"several", "UPDATE lost SET name=$1; SELECT set FROM lost",
			"? ? ? ?=$1; SELECT ? FROM ?"},
		{"empty", "", ""},
		{"truncated", "UPDATE lost SET name=\x00private", valueRedacted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ps := newPseudonymizer(testPseudonymKey(), nil)
			got := strings.Join(strings.Fields(ps.sqlText(tt.sql)), " ")
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}
