package agenttools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/llm"
)

func TestAGT05SafeStatement(t *testing.T) {
	previous := llm.RedactNumericLiteralsEnabled()
	t.Cleanup(func() { llm.SetRedactNumericLiterals(previous) })
	llm.SetRedactNumericLiterals(false)
	for _, tc := range []struct{ in, safe, kind string }{
		{"", "", ""},
		{" -- only comment", "", ""},
		{"/*meta*/ DO $$ BEGIN PERFORM 'fixture'; END $$", "DO (text hidden)", "DO"},
		{"; CREATE /*a*/ ROLE fixture LOGIN", "CREATE ROLE (text hidden)", "CREATE ROLE"},
		{"alter user fixture", "ALTER USER (text hidden)", "ALTER USER"},
		{"CALL foo('fixture')", "CALL (text hidden)", "CALL"},
		{"bad_input", "SQL (text hidden)", "SQL"},
		{"SELECT 1; CALL fixture()", "SQL (text hidden)", "SQL"},
		{"SELECT /*one /*two*/ */ 1 FROM orders WHERE card = 4111111111111111",
			"SELECT 1 FROM orders WHERE card = ?", "SELECT"},
		{"select(7), $1, $body$fixture$body$, 'literal' -- meta", "select(7), $1, $?$, '?'", "SELECT"},
		{`SELECT "My  ID",123456`, `SELECT "My  ID",?`, "SELECT"},
		{"VALUES ('unfinished", "VALUES ('?'", "VALUES"},
		{"WITH s AS (SELECT 1) TABLE s", "WITH s AS (SELECT 1) TABLE s", "WITH"},
		{"update x set y='a' where z=12345", "update x set y='?' where z=12345", "UPDATE"},
		{"INSERT INTO t VALUES (123456)", "INSERT INTO t VALUES (?)", "INSERT"},
		{"DELETE FROM t WHERE v = $2", "DELETE FROM t WHERE v = $2", "DELETE"},
		{"MERGE INTO t USING s", "MERGE INTO t USING s", "MERGE"},
		{"TABLE t;", "TABLE t;", "TABLE"},
		{`SELECT "id;2"`, `SELECT "id;2"`, "SELECT"},
	} {
		safe, kind := SafeStatement(tc.in)
		if safe != tc.safe || kind != tc.kind {
			t.Errorf("%q yielded %q (%s)", tc.in, safe, kind)
		}
		raw, err := json.Marshal(StatementText(tc.in))
		var got string
		if err != nil || json.Unmarshal(raw, &got) != nil || got != tc.safe {
			t.Errorf("marshaled %q as %s (%v)", tc.in, raw, err)
		}
		if second, _ := SafeStatement(safe); second != safe {
			t.Errorf("second pass changed %q", safe)
		}
	}
}

func TestAGT05Dashboard(t *testing.T) {
	for _, sql := range []string{"DO body", "call example()", "CREATE ROLE fixture",
		"alter role fixture", "ALTER /*comment*/ USER fixture", "CREATE USER fixture"} {
		if got := DashboardStatement("-- note\n" + sql); !strings.HasSuffix(got, " (text hidden)") {
			t.Errorf("visible utility %q", got)
		}
	}
	for _, sql := range []string{"", "/* note */ SELECT 'shown'", "CREATE TABLE x(a int)",
		"SELECT ';'", `SELECT "id;2"`} {
		if DashboardStatement(sql) != sql {
			t.Errorf("changed %q", sql)
		}
	}
}

func TestAGT05Attribution(t *testing.T) {
	for _, value := range []string{"/orders/:id", "handler@a-b.c_{d}", strings.Repeat("a", 64)} {
		if SafeTag(value) != value {
			t.Errorf("lost %q", value)
		}
	}
	for _, value := range []string{"", "two words", "A\tB", "a,b", strings.Repeat("a", 65)} {
		if SafeTag(value) != "(hidden)" {
			t.Errorf("kept %q", value)
		}
	}
	if SafeApplicationName("one two three four") != "one two three four" ||
		SafeApplicationName("one two three four five") != "(hidden)" ||
		SafeApplicationName("bad\nname") != "(hidden)" {
		t.Fatal("application_name policy was not applied")
	}
}
