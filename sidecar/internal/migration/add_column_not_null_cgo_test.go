//go:build cgo

package migration

import "testing"

// A foreign table takes a NOT NULL column without checking the remote
// rows, so the rule does not claim it fails.
func TestAddColumnNotNullIgnoresForeignTables(t *testing.T) {
	res := astClassify("ALTER FOREIGN TABLE app.f ADD COLUMN c text NOT NULL", 170000)
	if hasRule(res.All(), notNullRule) {
		t.Fatalf("foreign table flagged: %v", ruleIDs(res.All()))
	}
	res = astClassify("ALTER TABLE app.f ADD COLUMN c text NOT NULL", 170000)
	if !hasRule(res.All(), notNullRule) || res.Unrecognized() != 0 {
		t.Fatalf("table not flagged, or unrecognized: %+v", res)
	}
}

// A type that is not built in (an enum, a domain) is flagged too and
// stays unrecognized: a domain can carry a default or a CHECK.
func TestAddColumnNotNullOfUserType(t *testing.T) {
	res := astClassify("ALTER TABLE app.t ADD COLUMN s app.status NOT NULL", 170000)
	if !hasRule(res.All(), notNullRule) || res.Unrecognized() != 1 {
		t.Fatalf("rules %v, unrecognized %d; want the rule and 1", ruleIDs(res.All()),
			res.Unrecognized())
	}
}
