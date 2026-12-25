package coordinator

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// The local/meta split and the meta database monitored as itself have
// different row scopes even if they share a connection pool.
func (c *Coordinator) historyID() int {
	st := histstore.Resolve(c.Pool)
	if st.DB() == nil {
		return -2
	}
	if predicate, _ := st.Bind("{db:q}"); !st.Scoped() && predicate != "true" {
		return -1
	}
	return st.DatabaseID()
}

// Check the actual role and database, the registered history partition and
// the exact graded review. A fresh rollup read still requires SELECT now.
// A legacy row with no binding fails closed. No held grant is replayed.
const activeReview = `('queued','investigating','waiting_observation','waiting_operator')`

const targetBinding = `i.physical_database = current_database()
 AND i.database_oid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
 AND i.reviewer_oid=(SELECT oid FROM pg_catalog.pg_roles WHERE rolname=current_user)
 AND i.history_id=$3 AND i.history_id>=-1 AND i.actor='sage-review/v1'
 AND i.objective='query_regression' AND i.profile='review_telemetry_v1'
 AND EXISTS(SELECT FROM sage.review_run r WHERE r.id=i.run_id AND r.database_name=i.database_name
  AND r.kind='review' AND r.status IN ('done','partial'))`

const checkReview = `/* pg_sage */ WITH checked AS (
 SELECT i.run_id,i.revision,
  least(i.deadline,i.started_at+make_interval(days=>$2))<=now() AS expired,
  (` + targetBinding + `
  AND ((o.run_id IS NULL AND i.state<>'waiting_observation') OR
    (c.database_name=i.database_name AND c.profile=i.profile AND c.target=i.objective
     AND o.target=c.target AND o.profile=c.profile AND o.required_hours=c.required_hours
     AND o.started_at=c.started_at AND o.expires_at=c.expires_at
     AND c.state='collecting' AND c.expires_at>now()))) IS TRUE AS valid
 FROM sage.review_investigation i
 LEFT JOIN sage.review_observation o ON o.run_id=i.run_id
 LEFT JOIN sage.review_collection c ON c.origin_run_id=o.collection_id
 WHERE i.database_name=$1 AND i.state IN ` + activeReview + `)`

const resumeClaim = checkReview + `
 UPDATE sage.review_investigation i
 SET owner=$4,revision=i.revision+1,state='investigating',updated_at=now(),next_wake=NULL,
  lease_until=now()+make_interval(secs=>$5),reason='',
  deadline=least(i.deadline,i.started_at+make_interval(days=>$2)),
  remaining_calls=least(remaining_calls,$6),remaining_tokens=least(remaining_tokens,$7)
 FROM checked v WHERE v.valid AND NOT v.expired AND i.run_id=v.run_id AND i.revision=v.revision
  AND ($8::bigint=0 OR (i.run_id=$8 AND i.state='queued')) AND
  ((i.state='queued' AND (i.next_wake IS NULL OR i.next_wake<=now()))
   OR (i.state='waiting_observation' AND i.next_wake<=now())
   OR (i.state='investigating' AND i.lease_until<=now()))
 RETURNING i.run_id,i.revision,remaining_calls,remaining_tokens,pack_hash,discovery,report,
  model,profile,prompt`

// Expiring a reasoning task detaches its read work without terminating
// the independently bounded subscription. A changed binding retires it.
const stopInvalid = checkReview + `, ended AS (
 UPDATE sage.review_investigation i
 SET state=CASE WHEN v.expired THEN 'expired' ELSE 'inconclusive' END,
  revision=i.revision+1,updated_at=now(),next_wake=NULL,
  reason=CASE WHEN v.expired THEN 'investigation deadline reached'
    ELSE 'observation expired or target or authorization changed' END
 FROM checked v WHERE i.run_id=v.run_id AND i.revision=v.revision AND (v.expired OR NOT v.valid)
 RETURNING i.run_id,i.state,i.reason,v.valid
), detached AS (
 UPDATE sage.review_observation o SET state=e.state,last_error=e.reason
 FROM ended e WHERE o.run_id=e.run_id RETURNING o.collection_id,e.valid
)
 UPDATE sage.review_collection c
 SET state=CASE WHEN c.expires_at<=now() THEN 'expired' ELSE 'cancelled' END
 WHERE c.database_name=$1 AND c.state='collecting'
 AND (c.expires_at<=now() OR c.origin_run_id IN
  (SELECT collection_id FROM detached WHERE NOT valid)
  OR NOT EXISTS(SELECT FROM sage.review_investigation i
   WHERE i.run_id=c.origin_run_id AND i.database_name=$1 AND ` + targetBinding + `))`

type reviewWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func (c *Coordinator) expireWork(ctx context.Context, db reviewWriter) error {
	_, err := db.Exec(ctx, stopInvalid, c.Database, c.Config.Review.DeepReview.MaxDays,
		c.historyID())
	if err != nil {
		return fmt.Errorf("expire review observations: %w", err)
	}
	return nil
}

func (c *Coordinator) cancelDisabled(ctx context.Context) error {
	_, err := c.Pool.Exec(ctx, `/* pg_sage */ WITH stopped AS (
  UPDATE sage.review_investigation SET state='cancelled',revision=revision+1,
   next_wake=NULL,updated_at=now(),reason='deep review disabled'
  WHERE database_name=$1 AND state IN `+activeReview+`
  RETURNING run_id
 ), detached AS (
  UPDATE sage.review_observation SET state='cancelled',last_error='deep review disabled'
  WHERE run_id IN (SELECT run_id FROM stopped))
  UPDATE sage.review_collection SET state='cancelled'
  WHERE database_name=$1 AND state='collecting'`, c.Database)
	return err
}
