package schema

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// NewPreLeaseReviewForTest uses the original migration constants. The
// external test can then invoke the real review reader and scheduler,
// both of which depend on schema through the history store.
func NewPreLeaseReviewForTest(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p := testdb.PoolFor(t, testdb.CreateDatabase(t, "review_upgrade"))
	execAll(t, p, fullSchemaDDL, ddlReviewRuns, `
 INSERT INTO sage.review_run(database_name,kind,triggers,rubric_version,status,finished_at,
  overall_grade,overall_score,coverage_pct)
 VALUES ('orders','grade','{calendar}','pg_sage-rubric/1','done',now(),'B',82.5,100),
        ('orders','review','{first_look}','pg_sage-rubric/1','partial',now(),'C',76.5,80);
 INSERT INTO sage.review_grade(run_id,ordinal,dimension,title,letter,score,coverage,checks)
 SELECT id,0,'schema','Schema quality',overall_grade,overall_score,coverage_pct,'[]'
 FROM sage.review_run`)
	execAll(t, p, ddlDeepReview, `
 WITH r AS (
  INSERT INTO sage.review_run(database_name,kind,rubric_version,status,finished_at)
  VALUES ('orders','review','pg_sage-rubric/1','done',now()) RETURNING id
 ), i AS (
  INSERT INTO sage.review_investigation(run_id,database_name,owner,revision,profile,model,
   prompt,state,remaining_calls,remaining_tokens,lease_until,deadline,next_wake)
  SELECT id,'orders','old-worker',3,'review_telemetry_v1','old','old',
   'waiting_observation',5,500,now(),now()+interval '1 day',now() FROM r
  RETURNING run_id,profile,started_at,deadline
 )
 INSERT INTO sage.review_observation(run_id,profile,target,required_hours,state,
  started_at,expires_at,evidence)
 SELECT run_id,profile,'query_regression',2,'waiting_observation',
  started_at,deadline,'{"query_id":"legacy-1"}' FROM i`)
	return p
}
