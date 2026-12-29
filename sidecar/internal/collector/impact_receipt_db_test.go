package collector

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// One startup field should use existing time/category indexes in both
// placements, even when another database published a newer observation.
func TestImpactIntervalReceiptPlan(t *testing.T) {
	p := histfixture.NewPair(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Minute)
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		store := histstore.Resolve(p.Monitored)
		p.Noise(t, now.Add(-time.Second))
		tag, err := store.Exec(ctx, `INSERT INTO sage.snapshots
			(collected_at, category, data{dbcol})
			SELECT $1::timestamptz - g * interval '1 second', 'system', '{}'{dbval}
			FROM generate_series(1,20000) g`, at)
		if err != nil || tag.RowsAffected() != 20000 {
			t.Fatalf("%s populate older observations: %v, %v", mode, tag, err)
		}
		doc := fmt.Sprintf(`{"relation_continuity":{"at":%q}}`, at.Format(time.RFC3339))
		tag, err = store.Exec(ctx, `INSERT INTO sage.snapshots
			(collected_at, category, data{dbcol}) VALUES ($1,'system',$2::jsonb{dbval})`, at, doc)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s write latest: %v, %v", mode, tag, err)
		}
		if _, err := store.Exec(ctx, "ANALYZE sage.snapshots"); err != nil {
			t.Fatal(err)
		}
		m, err := priorContinuity(ctx, store, now)
		if err != nil || m == nil || !m.At.Equal(at) || !m.Reset.IsZero() {
			t.Fatalf("%s latest: %+v, %v", mode, m, err)
		}
		assertReceiptPlan(t, store, now)
		checkInvalidReceipts(t, store, at, now)
	}
}

func assertReceiptPlan(t *testing.T, store histstore.Store, at time.Time) {
	t.Helper()
	p, err := testdb.Explain(t.Context(), store, "ANALYZE",
		lastContinuitySQL, oldestPriceObservation(at))
	if err != nil || p.ActualRows != 1 {
		t.Fatalf("expected one startup result, got %g, %v", p.ActualRows, err)
	}
	if !p.Has(func(n testdb.PlanNode) bool {
		return n.Index != "" && n.ActualLoops > 0 && n.ActualRows > 0
	}) || p.Has(func(n testdb.PlanNode) bool {
		return n.ActualLoops > 0 && (n.NodeType == "Seq Scan" || n.Index != "" && n.ActualRows > 2)
	}) {
		t.Errorf("startup should fetch at most two rows via the history index: %s", p)
	}
}

func checkInvalidReceipts(t *testing.T, store histstore.Store, at, now time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if m, err := priorContinuity(ctx, store, now); m != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled restore returned %+v, %v", m, err)
	}
	stamp := at.Format(time.RFC3339)
	later := now.Format(time.RFC3339)
	for _, value := range []string{
		`null`, `{"at":"invalid"}`, fmt.Sprintf(`{"at":%q}`, later),
		fmt.Sprintf(`{"at":%q,"changed":{"123":%q}}`, stamp, later),
		fmt.Sprintf(`{"at":%q,"payload":%q}`, stamp, strings.Repeat("a", 5000)),
	} {
		tag, err := store.Exec(t.Context(), `UPDATE sage.snapshots s
			SET data=jsonb_build_object('relation_continuity',$1::jsonb)
			WHERE {db:s} AND s.category='system' AND s.collected_at=$2`, value, at)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("damage latest metadata: %v, %v", tag, err)
		}
		if m, err := priorContinuity(t.Context(), store, now); m != nil || err == nil {
			t.Errorf("invalid %d-byte marker returned %+v, %v", len(value), m, err)
		}
	}
}

func TestImpactIntervalReceiptExpiry(t *testing.T) {
	t.Parallel()
	sample := func(hour, inserts int64, prev *Snapshot) *Snapshot {
		s := &Snapshot{CollectedAt: time.Unix(hour*3600, 0).UTC(),
			System: SystemStats{RelationStatsEpoch: time.Unix(1, 0)},
			Tables: []TableStats{
				{SchemaName: "app", RelName: "one", RelID: 10, NTupIns: inserts},
				{SchemaName: "app", RelName: "two", RelID: 11, NTupIns: hour},
			}}
		s.ObserveRelations(prev)
		return s
	}
	start := sample(1, 100, nil)
	fell := sample(2, 1, start)
	fresh := sample(3, 150, fell)
	if fresh.ObservedSince(10, start.CollectedAt) || !fresh.ObservedSince(11, start.CollectedAt) ||
		!fresh.ObservedSince(10, fell.CollectedAt) {
		t.Fatal("interruption must only withhold the affected object until a fresh opening")
	}
	expired := sample(32, 151, fresh)
	if len(checkContinuity(t, expired).Changed) != 0 ||
		!expired.ObservedSince(10, fresh.CollectedAt) ||
		fresh.ObservedSince(10, start.CollectedAt) {
		t.Fatal("expired history retained or prior observation mutated")
	}
}
