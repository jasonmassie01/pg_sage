package sqltoken

import (
	"strings"
	"testing"
)

// The scanner owns syntax errors. Check that token boundaries remain inside
// the input even for partial fragments. No state or database is involved.
func TestTokenBoundaries(t *testing.T) {
	t.Parallel()
	const stmt = ` -- leading
 SELECT "odd""key", Alpha9$β, 12.75>=/*a /* b */ c*/$17,
 'a''b', E'c\'d', $tag$x $$ x$tag$, $$y$$, X+-- end
 1 -- tail`
	parts := []string{`SELECT`, `"odd""key"`, ",", "Alpha9$β", ",", "12.75", ">=", "$17", ",",
		`'a''b'`, ",", `E'c\'d'`, ",", `$tag$x $$ x$tag$`, ",", `$$y$$`, ",", "X", "+", "1"}
	want := []string{"select", `odd"key`, ",", "alpha9$β", ",", "12.75", ">=", "$17", ",",
		"'", ",", "'", ",", "'", ",", "'", ",", "x", "+", "1"}
	got := Tokenize(stmt)
	if len(got) != len(parts) {
		t.Fatalf("tokens: %+v", got)
	}
	prev := 0
	for i, tok := range got {
		ident := i == 0 || i == 1 || i == 3 || i == 17
		start := prev + strings.Index(stmt[prev:], parts[i])
		w := Token{Start: start, End: start + len(parts[i]), Text: want[i], Ident: ident, Quoted: i == 1}
		if tok != w {
			t.Errorf("token %d = %+v, want %+v", i, tok, w)
		}
		prev = w.End
	}
}

func TestTruncatedBodies(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", " \r\t\f\n", "--", "/* nested /* */", `"`} {
		if got := Tokenize(s); len(got) != 0 {
			t.Errorf("%q yielded %+v", s, got)
		}
	}
	for s, text := range map[string]string{"$": "$", "$1": "$1", "'a": "'", "$x$only": "'", "E'a\\": "'"} {
		got := Tokenize(s)
		if len(got) != 1 || got[0] != (Token{Text: text, End: len(s)}) {
			t.Errorf("%q yielded %+v", s, got)
		}
	}
}
