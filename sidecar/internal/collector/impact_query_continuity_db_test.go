package collector

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// The absence of earlier query samples is normal after retention. A
// surviving sample just one microsecond after the latest snapshot is a
// distinct observation. Without another catalog neither can pair with it.
func TestImpactIntervalQueryGap(t *testing.T) {
	p, fresh := boundarySetup(t)
	ctx := t.Context()
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		c := fresh()
		first := boundarySample(t, c, 0, time.Time{})
		boundaryPersist(t, c, first)
		mark := first.System.RelationContinuity
		store := histstore.Resolve(p.Monitored)
		p.Noise(t, mark.At.Add(time.Second), publicationQueryID)
		insert := `INSERT INTO sage.query_store
			(queryid,captured_at,calls,total_exec_time,mean_exec_time,rows{dbcol})
			SELECT $1,$2::timestamptz-g*interval '1 microsecond',
				20000-g,40000-2*g,2,20000-g{dbval}
			FROM generate_series(0,19999) g`
		tag, err := store.Exec(ctx, insert, publicationQueryID, mark.At)
		if err != nil || tag.RowsAffected() != 20000 {
			t.Fatalf("populate samples: %v, %v", tag, err)
		}
		if _, err := store.Exec(ctx, "ANALYZE sage.query_store"); err != nil {
			t.Fatal(err)
		}
		measureQueryGap(t, store, mark.At)
		checkGapReading(t, store, mark, true)
		tag, err = store.Exec(ctx, `DELETE FROM sage.query_store q
			WHERE {db:q} AND q.captured_at<=$1`, mark.At)
		if err != nil || tag.RowsAffected() != 20000 {
			t.Fatalf("expire old samples: %v, %v", tag, err)
		}
		checkGapReading(t, store, mark, true)
		checkLocalQueryHistory(t, p, mode, mark)
		tag, err = store.Exec(ctx, `INSERT INTO sage.query_store
			(queryid,captured_at,calls,total_exec_time,mean_exec_time,rows{dbcol})
			VALUES ($1,$2,1,2,2,1{dbval})`, publicationQueryID, mark.At.Add(time.Microsecond))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("write a later sample: %v, %v", tag, err)
		}
		checkGapReading(t, store, mark, false)
	}
}

func checkGapReading(t *testing.T, store histstore.Store, m *relationContinuity, want bool) {
	t.Helper()
	s, err := priorRelations(t.Context(), store, m, m.At.Add(time.Minute))
	if want {
		if err != nil || s == nil || len(s.Partitions) != 1 || !s.CollectedAt.Equal(m.At) {
			t.Errorf("%s intact publication held: %v", store.Mode(), err)
		}
	} else if err == nil || s != nil {
		t.Errorf("%s missing or unpaired history supplied a usable publication", store.Mode())
	}
}

func checkLocalQueryHistory(t *testing.T, p *histfixture.Pair,
	mode histstore.Mode, m *relationContinuity) {
	t.Helper()
	ctx := t.Context()
	if _, err := p.Monitored.Exec(ctx,
		"ALTER TABLE sage.query_store RENAME TO offline_samples"); err != nil {
		t.Fatal(err)
	}
	checkGapReading(t, histstore.Resolve(p.Monitored), m, mode == histstore.ModeMeta)
	if _, err := p.Monitored.Exec(ctx,
		"ALTER TABLE sage.offline_samples RENAME TO query_store"); err != nil {
		t.Fatal(err)
	}
}

func measureQueryGap(t *testing.T, store histstore.Store, at time.Time) {
	t.Helper()
	var doc []byte
	sql := "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) " + priorRelationsSQL
	err := store.QueryRow(t.Context(), sql, at, restartBytes, restartItems).Scan(&doc)
	if err != nil {
		t.Fatal(err)
	}
	var plans []struct {
		Plan struct {
			testdb.PlanNode
			Hits   int `json:"Shared Hit Blocks"`
			Reads  int `json:"Shared Read Blocks"`
			Writes int `json:"Temp Written Blocks"`
		}
		Elapsed float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(doc, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode startup plan: %v", err)
	}
	p := plans[0].Plan
	t.Logf("%s, 20000 prior queries, startup %.3f ms, shared hits %d reads %d, temp writes %d",
		store.Mode(), plans[0].Elapsed, p.Hits, p.Reads, p.Writes)
	if p.ActualRows != 4 || !p.Has(func(n testdb.PlanNode) bool {
		return n.ActualLoops > 0 && n.Index != "" && strings.Contains(n.IndexCond, "captured_at") &&
			n.ActualRows == 0
	}) {
		t.Errorf("expected four documents and an indexed newer-sample check: %s", p.PlanNode)
	}
}
