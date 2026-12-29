package collector

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/snapstore"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// Keep the same day for all 20,001 publications, including midnight runs.
// A newer record for another database must not spoil the latest sample.
func TestImpactIntervalRestartPlan(t *testing.T) {
	p := histfixture.NewPair(t)
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(-time.Hour)
	mark := &relationContinuity{At: at}
	ctx := t.Context()
	system, err := json.Marshal(SystemStats{RelationStatsEpoch: at.Add(-time.Hour),
		WALReadAt: at.Add(time.Second), RelationContinuity: mark})
	if err != nil {
		t.Fatal(err)
	}
	tables, err := json.Marshal([]TableStats{{RelID: 12, SchemaName: "x", RelName: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	rows := []snapstore.Row{
		{Category: "system", Data: system},
		{Category: "tables", Data: tables},
		{Category: "indexes", Data: []byte(`null`)},
		{Category: "partitions", Data: []byte(`[]`)},
	}
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		store := histstore.Resolve(p.Monitored)
		tag, err := store.Exec(ctx, `INSERT INTO sage.snapshots
			(collected_at,category,data{dbcol})
			SELECT $1::timestamptz - g * interval '1 second', 'tables', '[]'{dbval}
			FROM generate_series(1,20000) g`, at)
		if err != nil || tag.RowsAffected() != 20000 {
			t.Fatalf("populate history: %v, %v", tag, err)
		}
		p.Noise(t, at.Add(time.Second))
		if err := snapstore.NewWriter().Persist(ctx, p.Monitored, at, rows); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Exec(ctx, "ANALYZE sage.snapshots"); err != nil {
			t.Fatal(err)
		}
		assertRestartLookup(t, store, mark)
		assertRestartBytes(t, store, at)
	}
}

func assertRestartLookup(t *testing.T, store histstore.Store, mark *relationContinuity) {
	t.Helper()
	at := mark.At.Add(time.Minute)
	old, err := priorRelations(t.Context(), store, mark, at)
	if err != nil || old == nil || len(old.Tables) != 1 || old.Tables[0].RelID != 12 ||
		!old.CollectedAt.Equal(mark.At) {
		t.Fatalf("recover the latest scoped publication: %v", err)
	}
	p, err := testdb.Explain(t.Context(), store, "ANALYZE",
		priorRelationsSQL, mark.At, restartBytes, restartItems)
	if err != nil || p.ActualRows != 4 {
		t.Fatalf("expected four previous documents: %s, %v", p, err)
	}
	if !p.Has(func(n testdb.PlanNode) bool {
		return n.Index != "" && strings.Contains(n.IndexCond, "collected_at") &&
			n.ActualLoops > 0 && n.ActualRows > 0
	}) || p.Has(func(n testdb.PlanNode) bool {
		return n.ActualLoops > 0 && (n.NodeType == "Seq Scan" && n.ActualRows > 0 ||
			n.Index != "" && n.ActualRows > 8)
	}) {
		t.Errorf("restart should use a bounded time lookup: %s", p)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := priorRelations(ctx, store, mark, at); got != nil ||
		!errors.Is(err, context.Canceled) {
		t.Errorf("canceled catalog restore returned %v, %v", got != nil, err)
	}
}

// Count the JSON bytes that cross the wire, including JSON null (a
// legitimate empty index list). SQL NULL represents withheld evidence.
func assertRestartBytes(t *testing.T, store histstore.Store, at time.Time) {
	t.Helper()
	read := func(limit int) (int, int) {
		t.Helper()
		sql := `SELECT count(doc), coalesce(sum(octet_length(doc::text)),0)::int
			FROM (` + priorRelationsSQL + `) AS expanded(category,doc)`
		var docs, size int
		err := store.QueryRow(t.Context(), sql, at, limit, restartItems).Scan(&docs, &size)
		if err != nil {
			t.Fatalf("read %d-byte startup projection: %v", limit, err)
		}
		return docs, size
	}
	docs, size := read(restartBytes)
	if docs != 4 || size <= 100 || size >= restartBytes {
		t.Fatalf("unexpected payload: %d documents and %d bytes", docs, size)
	}
	if n, got := read(size); n != 4 || got != size {
		t.Errorf("lost evidence exactly at the aggregate byte limit: %d, %d", n, got)
	}
	if n, got := read(size - 1); n != 0 || got != 0 {
		t.Errorf("shipped evidence over the aggregate byte limit: %d, %d", n, got)
	}
}
