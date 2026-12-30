package agentposture

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/pgversion"
)

// recordPgvector makes the catalog name version as the installed pgvector
// until the test ends. AP-10 reads only the catalog, and the PostgreSQL 19
// image ships 1.0.0, which has every fix: no vulnerable build exists there.
func (f *fixture) recordPgvector(version string) {
	f.t.Helper()
	const set = "UPDATE pg_catalog.pg_extension SET extversion = $1 WHERE extname = 'vector'"
	var installed string
	if err := f.pool.QueryRow(f.ctx, "SELECT extversion FROM pg_catalog.pg_extension "+
		"WHERE extname = 'vector'").Scan(&installed); err != nil {
		f.t.Fatalf("pgvector version: %v", err)
	}
	f.t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), set, installed); err != nil {
			f.t.Errorf("restore pgvector version %s: %v", installed, err)
		}
	})
	if tag, err := f.pool.Exec(f.ctx, set, version); err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("record pgvector %s: %v rows, %v", version, tag.RowsAffected(), err)
	}
}

// AP-10 with pgvector 0.8.2: HNSW and IVFFlat indexes are both below their
// fixes, so both arms are critical and name the indexes. Each finding goes
// away at the release that fixes it.
func TestAP10_PgvectorBelowFixWithIndexes(t *testing.T) {
	f := newFixture(t)
	// testdb installs pgvector in public in every fixture database.
	f.exec("CREATE TABLE "+f.q("emb")+" (id int, v public.vector(3))",
		"CREATE INDEX emb_hnsw ON "+f.q("emb")+" USING hnsw (v public.vector_l2_ops)",
		"CREATE INDEX emb_ivf ON "+f.q("emb")+" USING ivfflat (v public.vector_l2_ops) "+
			"WITH (lists = 1)")
	f.recordPgvector("0.8.2")
	o := f.run("AP-10", f.env(nil))
	got := requireFinding(t, o, "vector/hnsw", Critical)
	requireContains(t, "AP-10 hnsw detail", got.Detail, "0.8.2", "0.8.4", f.q("emb_hnsw"))
	requireContains(t, "AP-10 hnsw fix", got.FixScript, "ALTER EXTENSION vector UPDATE")
	got = requireFinding(t, o, "vector/ivfflat", Critical)
	requireContains(t, "AP-10 ivfflat detail", got.Detail, "0.8.7", f.q("emb_ivf"))

	f.recordPgvector("0.8.4")
	o = f.run("AP-10", f.env(nil))
	requireNoFinding(t, o, "vector/hnsw")
	requireFinding(t, o, "vector/ivfflat", Critical)
	f.recordPgvector("1.0.0")
	o = f.run("AP-10", f.env(nil))
	requireNoFinding(t, o, "vector/hnsw")
	requireNoFinding(t, o, "vector/ivfflat")
}

// AP-10: pgvector (installed by testdb) without vector indexes is not
// reported.
func TestAP10_PgvectorWithoutIndexes(t *testing.T) {
	f := newFixture(t)
	f.exec("CREATE TABLE " + f.q("emb") + " (id int, v public.vector(3))")
	o := f.run("AP-10", f.env(nil))
	requireNoFinding(t, o, "vector/hnsw")
	requireNoFinding(t, o, "vector/ivfflat")
}

// AP-10's end-of-life arm against the live server: the finding is there
// exactly when the server's major is within 90 days of (or past) its end
// of life today; on PG14 in October 2026 it is.
func TestAP10_ServerEndOfLifeOnLiveServer(t *testing.T) {
	f := newFixture(t)
	env := f.env(nil)
	o := f.run("AP-10", env)
	major := env.VersionNum / 10000
	object := "PostgreSQL " + strconv.Itoa(major)
	eol, known := pgversion.EOLDate(major)
	if !known {
		requireNoFinding(t, o, object)
		return
	}
	end, _ := time.Parse("2006-01-02", eol)
	if time.Until(end) <= 90*24*time.Hour {
		got := requireFinding(t, o, object, Warning)
		requireContains(t, "AP-10 EOL detail", got.Detail, eol)
		return
	}
	requireNoFinding(t, o, object)
}
