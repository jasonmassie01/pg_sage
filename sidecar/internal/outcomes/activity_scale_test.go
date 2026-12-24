package outcomes

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Separate sessions test concurrent writers in activity_db_test.go. Keep
// this measurement on one transaction so other workers cannot affect it.
func TestActivityChangeIndexesKeepOldHarmAndLateVerdicts(t *testing.T) {
	ctx := t.Context()
	p := outcomesDB(t, "activity_scale")
	exec(t, p, `WITH seeded AS (
 INSERT INTO sage.action_log(executed_at,action_type,outcome,sql_executed)
 SELECT now()-interval '65 days','analyze','success',repeat(' ',200)
 FROM generate_series(1,12000) RETURNING id)
 INSERT INTO sage.action_outcome(action_log_id,action_class,predicted,
 prediction_method,verdict,decided_at)
 SELECT id,'analyze','{}','rule','neutral',now()-interval '60 days' FROM seeded`)
	now := time.Now().UTC().Truncate(time.Second)
	old := now.AddDate(0, -3, 0)
	bad := action(t, p, old, "create_index", "success", "DROP INDEX i")
	late := action(t, p, old, "analyze", "success", "")
	activityVerdict(t, p, bad, old.Add(time.Hour), "regressed")
	activityVerdict(t, p, late, now.Add(-time.Minute), "improved")
	exec(t, p, "VACUUM ANALYZE sage.action_log")
	exec(t, p, "VACUUM ANALYZE sage.action_outcome")
	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	r, err := ReadActivity(ctx, tx, "orders", ActivityQuery{Now: now, After: now.Add(-time.Hour)})
	if err != nil || len(r.Rows) != 1 || len(r.Outstanding) != 1 || r.Partial ||
		r.Rows[0].ActionID != late || r.Outstanding[0].ActionID != bad {
		t.Fatalf("old and late changes: %+v %v", r, err)
	}
	for _, table := range []string{"sage.action_log", "sage.action_outcome"} {
		s, err := testdb.XactScansOf(ctx, tx, table)
		if err != nil || s.Seq != 0 || s.IndexFetch > 250 {
			t.Errorf("%s: expected narrow index reads, got %+v: %v", table, s, err)
		}
	}
}
