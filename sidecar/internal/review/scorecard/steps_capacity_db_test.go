package scorecard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/review/reviewtest"
)

// A freshly upgraded database may have no statistics for these relations.
// Read the legal maximum before autovacuum can see the bulk load. Include
// a later, unrelated review so a missing ID predicate cannot pass by count.
// No concurrent writers here. Qualification and its approval race separately.
func TestGateStepsAtMaximumWindow(t *testing.T) {
	pool, ctx := livePool(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids := maxGateSeed(t, ctx, tx)
	for _, mode := range []string{"force_custom_plan", "force_generic_plan", "nested"} {
		ok := t.Run(mode, func(t *testing.T) {
			sample := ids
			if mode == "nested" {
				// The original ANY predicate also gave duplicates set semantics.
				sample = append(append([]int64{}, ids...), ids[0], ids[len(ids)-1])
				_, err := tx.Exec(ctx, `SET LOCAL enable_hashjoin=off;
 SET LOCAL enable_mergejoin=off; SET LOCAL plan_cache_mode=force_custom_plan`)
				if err != nil {
					t.Fatal(err)
				}
			} else if _, err := tx.Exec(ctx, "SELECT set_config('plan_cache_mode',$1,true)",
				mode); err != nil {
				t.Fatal(err)
			}
			showGatePlan(t, ctx, tx, sample)
			read, stop := context.WithTimeout(ctx, 20*time.Second)
			defer stop()
			steps, err := NewStore(tx).steps(read, sample)
			if err != nil || len(steps) != 20000 {
				t.Fatalf("10,000 reviews yielded %d steps: %v", len(steps), err)
			}
			for i, st := range steps {
				if st.RunID != ids[i/2] || st.Verdict != "improved" || !st.Accepted ||
					st.Reverted || st.Origin != []string{"model", "generator"}[i%2] {
					t.Fatalf("wrong review or outcome at step %d: %+v", i, st)
				}
			}
		})
		if !ok {
			break
		}
	}
}

func maxGateSeed(t *testing.T, ctx context.Context, tx pgx.Tx) []int64 {
	t.Helper()
	_, err := tx.Exec(ctx, `WITH runs AS (
 INSERT INTO sage.review_run(database_name,kind,rubric_version,status,finished_at)
 SELECT 'shop','review','pg_sage-rubric/1','done',now() FROM generate_series(1,10001)
 RETURNING id), models AS (
 INSERT INTO sage.review_model_run(run_id,attempt,role,model,prompt_version,pack_hash,
 output_sha256,status) SELECT id,1,'rank','m1','review-03a/1',$1,$1,'done' FROM runs),
 plans AS (INSERT INTO sage.plan (goal,origin,origin_ref,status,plan_hash,created_by)
 SELECT 'fixture','model',id::text,'running',$1,'review' FROM runs
 RETURNING id,origin_ref::bigint AS run_id), link AS (
 INSERT INTO sage.review_plan(run_id,plan_id,plan_hash) SELECT run_id,id,$1 FROM plans),
 steps AS (INSERT INTO sage.plan_step(plan_id,ordinal,kind,action_type,proposed_sql,
 metric,expected_direction,expected_source,deadline_minutes,on_improved,on_no_change,
 on_regressed,on_inconclusive,on_expired,state,attempt,executed_at,verdict)
 SELECT id,n,'action','analyze','ANALYZE t','time_per_call','down','none',60,
 'keep','keep','revert_step','keep','keep','kept',1,now(),'improved'
 FROM plans CROSS JOIN generate_series(1,2) n RETURNING id,plan_id,ordinal)
 INSERT INTO sage.plan_step_origin(step_id,plan_id,run_id,origin,origin_ref)
 SELECT s.id,p.id,p.run_id,CASE WHEN ordinal=1 THEN 'model' ELSE 'generator' END,
 CASE WHEN ordinal=1 THEN 'm1' ELSE 'maintenance' END
 FROM steps s JOIN plans p ON p.id=s.plan_id`, reviewtest.Hex64)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, `SELECT id FROM sage.review_run ORDER BY id LIMIT 10000`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) != 10000 {
		t.Fatalf("gate fixture has %d reviews: %v", len(ids), err)
	}
	return ids
}

func showGatePlan(t *testing.T, ctx context.Context, tx pgx.Tx, ids []int64) {
	t.Helper()
	rows, err := tx.Query(ctx, "EXPLAIN "+stepsSQL, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(line, "cost=") {
			t.Logf("scorecard node %.170s", line)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
