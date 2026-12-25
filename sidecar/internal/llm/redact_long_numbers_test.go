package llm

import "testing"

func TestAGT05RedactLongNumbers(t *testing.T) {
	// Stateless scan. Query literals and comments are handled before this step.
	const sanitized = "SELECT ($1), $123456, id123456, ?, 12.345, ?"
	for in, want := range map[string]string{
		"":                     "",
		"12345,123456,123_456": "12345,?,?",
		"SELECT ($1), $123456, id123456, 0.12345, 12.345, 123456e2": sanitized,
		"VALUES (-123456, 777777, +123456)":                         "VALUES (?, ?, ?)",
		`SELECT "123456" FROM t LIMIT 123456`:                       `SELECT "123456" FROM t LIMIT ?`,
		"SELECT 0xff012345,0b010101,0o123456":                       "SELECT ?,?,?",
	} {
		if got := RedactLongNumbers(in); got != want {
			t.Errorf("%s yielded %q want %q", in, got, want)
		}
	}
}
