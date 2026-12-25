package sqlident

import "testing"

// Pure functions on immutable strings. SQL callers validate the grammar.
func TestUnquoteSource(t *testing.T) {
	for _, tc := range []struct{ raw, sql, catalog string }{
		{"", "", ""}, {"Orders", "orders", "Orders"}, {`"Orders"`, "Orders", "Orders"},
		{`"a""b"`, `a"b`, `a"b`}, {`"  X  "`, "  X  ", "  X  "},
		{`"with.dot"`, "with.dot", "with.dot"}, {"ABC$0", "abc$0", "ABC$0"},
		{"ÄB", "Äb", "ÄB"}, {`"`, `"`, `"`}, {`"unClosed`, `"unClosed`, `"unClosed`},
	} {
		if got := Unquote(tc.raw); got != tc.sql {
			t.Errorf("SQL %q -> %q", tc.raw, got)
		}
		if got := UnquoteCatalog(tc.raw); got != tc.catalog {
			t.Errorf("catalog %q -> %q", tc.raw, got)
		}
	}
}
