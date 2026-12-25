package workpack

import (
	"bytes"
	"strings"
	"testing"
)

// Exercise the unquoted names produced by catalog collection, then follow a
// candidate's local link through the same masking path into the sealed tier.
func TestForModelRawCatalogNames(t *testing.T) {
	const schema, table, idx, col = "North America", "Client Ledger", "Ledger-Key", "Due Date"
	const relation = schema + "." + table
	const indexID = "index/idx/" + schema + "." + idx
	const sql = `CREATE INDEX "Ledger-Key" ON "North America"."Client Ledger" ("Due Date")`
	local := withSections(t, modelFixture(t), map[string]any{
		fileSchema: Schema{Tables: []TableFact{{
			ID: "schema/table/" + relation, Table: relation,
			Columns: []ColumnFact{{Name: col, Type: "date"}}, Indexes: []string{sql},
		}}},
		fileIndexes: Indexes{Indexes: []IndexFact{{
			ID: indexID, Schema: schema, Table: table, Index: idx, Definition: sql,
			DuplicateOf: []string{schema + "." + idx},
		}}},
		fileStats: Stats{Columns: []ColumnStats{{
			ID: "stats/column/" + relation + "." + col, Table: relation, Column: col,
		}}},
	})
	m := hashed(t, local)
	keys := make(map[string]string)
	for alias, name := range m.Pseudonyms {
		keys[name] = alias
	}
	sealed := tierBytes(m)
	for _, name := range []string{schema, table, idx, col} {
		if !pseudonymRE.MatchString(keys[name]) || bytes.Contains(sealed, []byte(name)) {
			t.Errorf("raw catalog name %q was not consistently masked", name)
		}
	}
	if !bytes.Contains(local.File(fileIndexes), []byte(indexID)) {
		t.Fatal("masking changed the local tier")
	}
	pair := keys[schema] + "." + keys[table]
	checkRawNameLink(t, m, keys, "schema/table/"+relation, "schema/table/"+pair)
	checkRawNameLink(t, m, keys, indexID, "index/idx/"+keys[schema]+"."+keys[idx])
	checkRawNameLink(t, m, keys, "stats/column/"+relation+"."+col,
		"stats/column/"+pair+"."+keys[col])
}

func checkRawNameLink(t *testing.T, m *Pack, keys map[string]string, id, want string) {
	t.Helper()
	got := ModelEvidenceID(id, keys)
	f, err := Resolve(m, got)
	if err != nil || got != want || f.ID != want || !bytes.Contains(f.Value, []byte(want)) {
		t.Errorf("candidate link %q became %q, want a resolved %q, error %v", id, got, want, err)
	}
}

// No external state. Each case owns its pseudonymizer and reads an immutable name set.
func TestRawNameBoundaries(t *testing.T) {
	names := map[string]bool{"Client Ledger": true, "North America": true,
		`a"b`: true, "id": true, "Ledger": true, "Jobs.Daily": true}
	for _, tc := range []struct{ raw, quoted string }{
		{"Client Ledger", `"Client Ledger"`},
		{`a"b`, `"a""b"`},
		{"North America.Client Ledger", `"North America"."Client Ledger"`},
		{`North America.a"b`, `"North America"."a""b"`},
		{"Jobs.Daily", `"Jobs.Daily"`},
		{"North America.Jobs.Daily", `"North America"."Jobs.Daily"`},
		{"Jobs.Daily.Client Ledger", `"Jobs.Daily"."Client Ledger"`},
		{"North America.Jobs.Daily.id", `"North America"."Jobs.Daily".id`},
		{"North America.Client Ledger.id", `"North America"."Client Ledger".id`},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			ps := newPseudonymizer(testPseudonymKey(), names)
			want := ps.text(tc.quoted)
			if got := ps.walk(tc.raw, "table"); got != want || strings.Contains(want, " ") {
				t.Errorf("field %q became %q, SQL spelling yields %q", tc.raw, got, want)
			}
			if got := ps.id("index/idx/" + tc.raw); got != "index/idx/"+want {
				t.Errorf("raw link %q differs from quoted spelling %q", got, want)
			}
		})
	}
}

func TestRawNamePreservesUnknownTextAndFixedKeys(t *testing.T) {
	names := map[string]bool{"Client Ledger": true, "setting": true, "work_mem": true}
	ps := newPseudonymizer(testPseudonymKey(), names)
	for _, raw := range []string{"", "Client Ledgers", "SELECT Client Ledger FROM other",
		`SELECT "Client Ledgers" FROM other`, "other." + strings.Repeat("x.", 500)} {
		if got := ps.walk(raw, "text"); got != raw {
			t.Errorf("changed unrelated text %q", raw)
		}
	}
	if got := ps.id("setting/work_mem"); got != "setting/work_mem" {
		t.Errorf("rewrote a fixed key as %q", got)
	}
	if got := ModelEvidenceID("table/av/Client Ledger", nil); got != "table/av/Client Ledger" {
		t.Errorf("unexpected masking in a plain tier %q", got)
	}
}
