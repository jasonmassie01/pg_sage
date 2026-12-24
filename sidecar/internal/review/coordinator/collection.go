package coordinator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/querystore"
)

// A query regression requires the last two completed UTC hours. Subscribe
// only to the existing rollups. No extra samples or changes to retention.
// The first subscription fixes a 30-day reuse horizon, independent of any
// review deadline. A later reader must recheck the pair, even after a wake.
const subscriptionDays = 30

// A wake reads the hour that closed before it, so it waits until the rollup
// worker has written that hour, plus a margin for a slow pass. The leader's
// trigger tick claims the due wake a few minutes later still.
const observationWake = time.Hour + querystore.RollupSettled + 5*time.Minute

func (e *episode) finish(ctx context.Context, state, why string) error {
	return e.settle(ctx, state, why, stageStop{})
}

func (e *episode) settle(ctx context.Context, state, why string, stop stageStop) error {
	start := time.Now()
	err := pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if stop.failure != nil {
			err := e.writeStage(ctx, tx, start, "failure", "failed", why, stop.failure)
			if err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `/* pg_sage */
 UPDATE sage.review_investigation SET state=$5,reason=$6,updated_at=now(),
 next_wake=CASE WHEN $5='waiting_observation' THEN
  date_trunc('hour',now(),'UTC')+make_interval(secs=>$7) END
 WHERE `+owns+` AND NOT EXISTS (
  SELECT FROM sage.review_observation o LEFT JOIN sage.review_collection c
   ON c.origin_run_id=o.collection_id AND c.database_name=$4
  WHERE o.run_id=$1 AND (c.state IS DISTINCT FROM 'collecting'
   OR c.expires_at<=now() OR c.expires_at<>o.expires_at))`,
			e.RunID, e.Owner, e.Revision, e.Database, state, why, observationWake.Seconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrFence
		}
		if stop.code != "" {
			if err := e.recordStop(ctx, tx, why, stop); err != nil {
				return err
			}
		}
		return e.settleObservation(ctx, tx, state, why)
	})
	if err != nil {
		return fmt.Errorf("settle review %d: %w", e.RunID, err)
	}
	return nil
}

type observationLease struct {
	id               int64
	started, expires time.Time
}

func (e *episode) settleObservation(ctx context.Context, tx pgx.Tx, state, why string) error {
	complete := state == "concluded" && e.Discovery.To != nil
	if state != "waiting_observation" && !complete {
		return e.stopObservation(ctx, tx, state, why)
	}
	sub, err := e.subscription(ctx, tx, state == "waiting_observation")
	if sub == nil || err != nil {
		return err
	}
	hours, until, status := 0, e.ObservedUntil, "collecting"
	if state == "concluded" {
		hours, until, status = 2, e.Discovery.To, "complete"
	} else if until != nil {
		hours = 1
	}
	tag, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.review_collection
 SET state=$3,observed_hours=$4,observed_until=$5
 WHERE origin_run_id=$1 AND database_name=$2 AND state='collecting' AND expires_at>now()`,
		sub.id, e.Database, status, hours, until)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrFence
	}
	return e.attach(ctx, tx, sub, state)
}

// The transaction already holds the investigation's write fence. A single
// live subscription per database/profile/target can outlast several reviews.
func (e *episode) subscription(ctx context.Context, tx pgx.Tx, create bool) (
	*observationLease, error) {
	s := &observationLease{}
	err := tx.QueryRow(ctx, `/* pg_sage */
 SELECT c.origin_run_id,c.started_at,c.expires_at
 FROM sage.review_collection c JOIN sage.review_investigation i ON i.run_id=c.origin_run_id
 WHERE c.database_name=$1 AND c.profile=$2 AND c.target='query_regression'
 AND c.state='collecting' AND c.expires_at>now() AND i.database_name=$1
 AND `+targetBinding+` FOR UPDATE OF c`, e.Database, e.Profile, e.historyID()).
		Scan(&s.id, &s.started, &s.expires)
	if errors.Is(err, pgx.ErrNoRows) {
		if !create {
			return nil, nil
		}
		err = tx.QueryRow(ctx, `/* pg_sage */ INSERT INTO sage.review_collection
  (origin_run_id,database_name,profile,target,expires_at)
  VALUES($1,$2,$3,'query_regression',now()+make_interval(days=>$4))
  RETURNING origin_run_id,started_at,expires_at`, e.RunID, e.Database, e.Profile,
			subscriptionDays).Scan(&s.id, &s.started, &s.expires)
	}
	return s, err
}

func (e *episode) attach(ctx context.Context, tx pgx.Tx, s *observationLease, state string) error {
	tag, err := tx.Exec(ctx, `/* pg_sage */
 INSERT INTO sage.review_observation AS o(run_id,collection_id,profile,target,required_hours,
  state,started_at,expires_at,evidence)
 SELECT run_id,$2,profile,objective,2,$3,$4,$5,discovery
 FROM sage.review_investigation WHERE run_id=$1 AND database_name=$6
 ON CONFLICT(run_id) DO UPDATE SET state=excluded.state,evidence=excluded.evidence
 WHERE o.collection_id=excluded.collection_id AND o.expires_at=excluded.expires_at`,
		e.RunID, s.id, state, s.started, s.expires, e.Database)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrFence
	}
	return nil
}

func (e *episode) stopObservation(ctx context.Context, tx pgx.Tx, state, why string) error {
	_, err := tx.Exec(ctx, `/* pg_sage */ WITH stopped AS (
 UPDATE sage.review_observation SET state=$2,last_error=$3 WHERE run_id=$1
 RETURNING collection_id)
 UPDATE sage.review_collection SET state='cancelled'
 WHERE origin_run_id IN (SELECT collection_id FROM stopped)
 AND database_name=$4 AND state='collecting'`, e.RunID, state, why, e.Database)
	return err
}
