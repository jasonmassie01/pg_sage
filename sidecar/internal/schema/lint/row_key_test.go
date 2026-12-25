package lint

import (
	"fmt"
	"testing"
)

func TestRowIdentityAndJSONNotes(t *testing.T) {
	db, ctx := requireDB(t)
	s := createSchema(t, db, ctx)
	for _, ddl := range []string{
		"CREATE TABLE %s.good (id bigint NOT NULL UNIQUE, data jsonb)",
		"CREATE TABLE %s.nullable (id bigint UNIQUE)",
		"CREATE TABLE %s.partial (id bigint NOT NULL)",
		"CREATE UNIQUE INDEX p_unique ON %s.partial(id) WHERE id > 0",
		"CREATE TABLE %s.root (id bigint) PARTITION BY LIST(id)",
		"CREATE TABLE %[1]s.child PARTITION OF %[1]s.root DEFAULT",
	} {
		if _, err := db.Exec(ctx, fmt.Sprintf(ddl, s)); err != nil {
			t.Fatal(err)
		}
	}
	opts := defaultOpts(s)
	opts.MinTableRows = -1
	keys, err := (&ruleNoPrimaryKey{}).Check(ctx, db, opts)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"good": false, "nullable": true, "partial": true,
		"root": true, "child": false} {
		if got := findingForTable(keys, s, name) != nil; got != want {
			t.Errorf("%s finding = %v, want %v", name, got, want)
		}
	}
	js, err := (&ruleJsonbInJoins{}).Check(ctx, db, opts)
	if err != nil {
		t.Fatal(err)
	}
	f := findingForTable(js, s, "good")
	if f == nil || f.SQL != "" || runtimeLintRule(f.RuleID) {
		t.Errorf("JSON note %+v", f)
	}
}

func TestRuntimeLintOwnsOnlySchemaChecks(t *testing.T) {
	for _, id := range []string{"lint_sequence_overflow", "lint_txid_age", "lint_mxid_age",
		"lint_overlapping_index", "lint_bloated_table", "lint_jsonb_in_joins"} {
		if runtimeLintRule(id) {
			t.Errorf("duplicate output owner %s", id)
		}
	}
	if !runtimeLintRule("lint_no_primary_key") {
		t.Fatal("missing row key rule")
	}
}
