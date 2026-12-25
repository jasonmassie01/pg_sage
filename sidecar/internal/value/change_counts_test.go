package value

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestChangeCountsUseOutcomesAndMerge(t *testing.T) {
	var c ChangePeriods
	c.add("success", "improved", false, true, true, 1)
	c.add("success", "neutral", true, true, false, 2)
	c.add("rolled_back", "improved", true, false, false, 1)
	c.add("failed", "improved", false, true, true, 30)
	c.add("", "", false, true, true, 1)
	got := mergeResults([]SourceResult{{Name: "a", Snapshot: Snapshot{Changes: &c}},
		{Name: "b", Snapshot: Snapshot{Changes: &c}}})
	if got.Changes == nil || got.Changes.Total.Done != 8 || got.Changes.Total.Helped != 2 ||
		got.Changes.Total.Undone != 2 || got.Changes.Total.Person != 6 ||
		got.Changes.Month.Done != 6 || got.Changes.Week.Automatic != 2 {
		t.Fatalf("wrong periods %+v", got.Changes)
	}
}

func TestChangeCountsCountEachAppliedChange(t *testing.T) {
	dsn := testdb.CreateDatabase(t, "change_counts")
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	_, err = pool.Exec(ctx, `INSERT INTO sage.action_log(executed_at,action_type,sql_executed,
		outcome,approved_by) SELECT $1,'vacuum','VACUUM public.orders','success',7
		FROM generate_series(1,2)`, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readChanges(ctx, pool, Filter{Since: now})
	if err != nil || got.Total.Done != 2 || got.Total.Person != 2 || got.Total.Helped != 0 {
		t.Fatalf("two vacuums %+v %v", got, err)
	}
	got, err = readChanges(ctx, pool, Filter{Until: now})
	if err != nil || got.Total.Done != 0 {
		t.Fatalf("exclusive end %+v %v", got, err)
	}
	pool.Close()
	if _, err := readChanges(ctx, pool, Filter{}); err == nil {
		t.Fatal("masked closed pool")
	}
}
