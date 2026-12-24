package schema_test

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
)

// Advisory lock concurrency is covered by schema bootstrap tests. Here the
// important ordering is old rows, migration, repeat boot, scheduler restart.
func TestReviewObservationLeaseUpgrade(t *testing.T) {
	ctx := t.Context()
	p := schema.NewPreLeaseReviewForTest(t)
	store := rubric.NewStore(p)
	before, err := store.Oldest(ctx, "orders", 3)
	if err != nil || len(before) != 3 || before[0].Kind != "grade" ||
		before[1].Kind != "review" || before[1].Status != "partial" ||
		before[0].Grade.OverallScore != 82.5 || before[1].Grade.Known != 1 {
		t.Fatalf("invalid historical rubric fixture: %+v err=%v", before, err)
	}
	id := before[2].ID
	var old string
	if err = p.QueryRow(ctx, `SELECT to_jsonb(o)::text FROM sage.review_observation o
 WHERE run_id=$1`, id).Scan(&old); err != nil {
		t.Fatal(err)
	}
	for boot := range 2 {
		if err := schema.Bootstrap(ctx, p); err != nil {
			t.Fatalf("upgrade boot %d: %v", boot, err)
		}
		assertLegacyRubric(t, p, before)
		var unchanged bool
		err = p.QueryRow(ctx, `SELECT (to_jsonb(o)-'collection_id'-'last_error')=$2::jsonb
 AND o.collection_id IS NULL AND o.last_error='' AND i.state='waiting_observation'
 AND i.database_oid IS NULL AND i.history_id IS NULL AND i.physical_database IS NULL
 AND i.reviewer_oid IS NULL AND i.revision=3 AND NOT EXISTS(SELECT FROM sage.review_collection)
 FROM sage.review_observation o JOIN sage.review_investigation i USING(run_id)
 WHERE o.run_id=$1`, id, old).Scan(&unchanged)
		if err != nil || !unchanged {
			t.Fatalf("boot %d altered old observation or granted a lease: %v", boot, err)
		}
	}
	assertLegacyWake(t, p, id)
	assertLegacyRubric(t, p, before)
}

func assertLegacyRubric(t *testing.T, p *pgxpool.Pool, before []rubric.Run) {
	t.Helper()
	ctx := t.Context()
	rows, err := rubric.NewStore(p).Oldest(ctx, "orders", 4)
	if err != nil || !reflect.DeepEqual(rows, before) {
		t.Fatalf("migration changed historical grades: %+v err=%v", rows, err)
	}
	for _, r := range before[:2] {
		v, err := coordinator.ByID(ctx, p, "orders", r.ID)
		if err != nil || v != nil {
			t.Fatalf("fabricated investigation for rubric-only run %d: %+v %v", r.ID, v, err)
		}
	}
}

func assertLegacyWake(t *testing.T, p *pgxpool.Pool, id int64) {
	t.Helper()
	ctx := t.Context()
	cfg := config.DefaultConfig()
	cfg.Review.DeepReview.Enabled = true
	c := coordinator.Coordinator{Config: cfg, Pool: p, Owner: "new-leader", Database: "orders"}
	for range 2 {
		if err := c.Resume(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := coordinator.ByID(ctx, p, "orders", id)
		if err != nil || got == nil || got.State != "inconclusive" || got.Revision != 4 ||
			got.NextWake != nil || got.RemainingCalls != 5 || got.RemainingTokens != 500 ||
			got.Plan != nil || got.Usage.Runs != 0 || len(got.Stages) != 0 ||
			got.Observation == nil || got.Observation.Collection != nil ||
			got.Observation.State != "inconclusive" || got.Observation.LastError == "" ||
			got.Observation.Evidence.QueryID != "legacy-1" ||
			!got.Observation.ExpiresAt.Equal(got.Deadline) {
			t.Fatalf("resumed unbound work or lost original evidence: %+v %v", got, err)
		}
	}
}
