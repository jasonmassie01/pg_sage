package workpack

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// A schema section is bounded independently of indexes and statement samples.
// An otherwise complete schema also cannot list historical, now dropped columns.
func TestHashedSQLIncompleteCatalog(t *testing.T) {
	const def = `CREATE INDEX o_live ON public.orders USING btree (id, archive_bucket)`
	sc := fixtureSchema()
	sc.Truncated = true
	sc.Tables[0].Constraints = []string{`CHECK ("stale""field" IS NOT NULL)`}
	sc.Tables[0].Indexes = []string{def + ` INCLUDE ("private.key")`}
	sc.Tables[0].PartitionKey = `RANGE ("old key")`
	idx := fixtureCatalog()[fileIndexes].(Indexes)
	idx.Indexes[0].Definition = def
	local := withSections(t, modelFixture(t), map[string]any{fileSchema: sc, fileIndexes: idx})
	before := tierBytes(local)
	plain := mustForModel(t, local, ModelOptions{})
	m := hashed(t, local)
	for _, marker := range []string{"archive_bucket", "stale", "private.key", "old key"} {
		if !bytes.Contains(tierBytes(plain), []byte(marker)) {
			t.Fatalf("unhashed tier lost %q", marker)
		}
		if bytes.Contains(tierBytes(m), []byte(marker)) {
			t.Errorf("hashed tier exposed %q", marker)
		}
	}
	if !bytes.Equal(before, tierBytes(local)) {
		t.Fatal("model preparation modified the local pack")
	}
	var got Indexes
	decodeModel(t, m, fileIndexes, &got)
	ps := newPseudonymizer(testPseudonymKey(), nil)
	for _, name := range []string{"o_live", "public", "orders", "id"} {
		alias := ps.name(name)
		if !strings.Contains(got.Indexes[0].Definition, alias) || m.Pseudonyms[alias] != name {
			t.Errorf("index lost its catalogued alias for %q", name)
		}
	}
}

func TestHashedSQLHistoricalQuery(t *testing.T) {
	for _, tt := range []struct{ sql, hidden string }{
		{`SELECT ID, Email_Private FROM Public.ORDERS`, "Email_Private"},
		{`SELECT "Client""Key" FROM orders`, "Client"},
		{`SELECT a.secret_π FROM orders a`, "secret_π"},
		{`SELECT unlisted$column FROM orders`, "unlisted$column"},
		{`SELECT name FROM orders`, "name"},
		{`SELECT U&"vault\0061" FROM orders`, "vault"},
		{`SELECT "lost column`, "lost column"},
		{`SELECT "bad` + "\x00" + `tail_secret" FROM orders`, "tail_secret"},
		{`SELECT * FROM deleted_relation`, "deleted_relation"},
		{``, ""},
	} {
		t.Run(tt.hidden, func(t *testing.T) {
			q := Texts{Texts: []QueryText{{QueryID: "1", Text: tt.sql}}}
			local := withSections(t, modelFixture(t), map[string]any{fileTexts: q})
			var got Texts
			decodeModel(t, hashed(t, local), fileTexts, &got)
			out := got.Texts[0].Text
			if tt.hidden == "" && out != "" {
				t.Errorf("empty SQL became %q", out)
			}
			if tt.hidden != "" && strings.Contains(out, tt.hidden) {
				t.Errorf("statement sample exposed %q", tt.hidden)
			}
		})
	}
}

func TestHashedSQLMissingSchemaDB(t *testing.T) {
	p := histfixture.NewPair(t)
	p.Switch(t, histstore.ModeMonitored)
	clearPacks(t, p)
	seedFixture(t, p.Monitored)
	seedCatalog(t, p)
	_, err := p.Monitored.Exec(t.Context(), `ALTER TABLE public.orders ADD COLUMN archive_bucket int;
		CREATE INDEX archive_sample_idx ON public.orders(archive_bucket)`)
	if err != nil {
		t.Fatal(err)
	}
	local, err := Build(t.Context(), p.Monitored, sectionRequest())
	if err != nil {
		t.Fatal(err)
	}
	local = withSections(t, local, map[string]any{
		fileSchema: Schema{Truncated: true}, fileStats: Stats{},
	})
	marker := []byte("archive_bucket")
	if !bytes.Contains(local.File(fileIndexes), marker) {
		t.Fatal("index fixture missing from the local pack")
	}
	if bytes.Contains(tierBytes(hashed(t, local)), marker) {
		t.Fatal("index definition exposed a column omitted by the schema cap")
	}
}
