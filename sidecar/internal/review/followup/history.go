package followup

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/querystore"
)

const (
	maxRowsPerInterval = 16384
	maxGroups          = 3072
)

var errLimit = errors.New("query-store comparison limit exceeded")

// Anchor inside each interval. A sample before the cut would attribute
// calls spanning execution or reversal to the new state. Read at most
// one extra row per interval and reject any incomplete scan. Aggregate
// each interval before moving to the next so a three-window comparison
// need not sort up to 49,152 raw samples at once.
// The min/max endpoints equal the first/last values only after rejecting
// counter decreases, unknown epochs and ambiguous sample ordering.
var counters = `/* pg_sage review_telemetry_v1 */
 SELECT w.slot,r.*,count(*) OVER ()>$3::bigint
 FROM unnest($1::timestamptz[]) WITH ORDINALITY w(start_at,slot)
 CROSS JOIN LATERAL (
  WITH source AS (
   SELECT q.captured_at,q.queryid,q.calls,q.total_exec_time,q.stats_epoch
   FROM sage.query_store q
   WHERE {db:q} AND q.queryid<>0 AND q.captured_at>=w.start_at
    AND q.captured_at<w.start_at+interval '30 minutes'
   LIMIT $2
  ), steps AS (
   SELECT s.*, lag(captured_at) OVER p AS prev_at, lag(calls) OVER p AS prev_calls,
    lag(total_exec_time) OVER p AS prev_total_exec_time,
    lag(stats_epoch) OVER p AS prev_stats_epoch
   FROM source s WINDOW p AS (PARTITION BY queryid ORDER BY captured_at)
  )
  SELECT queryid, min(calls), max(calls), min(total_exec_time), max(total_exec_time),
   CASE WHEN bool_and(stats_epoch IS NOT NULL AND isfinite(stats_epoch)
      AND stats_epoch<=captured_at) THEN min(stats_epoch) END,
   count(DISTINCT date_bin(interval '1 minute',captured_at,w.start_at))
     FILTER (WHERE calls>prev_calls),
   bool_or(calls<0 OR total_exec_time<0 OR total_exec_time>='Infinity'::float8
    OR (prev_at IS NOT NULL AND (captured_at<=prev_at
     OR (calls=prev_calls AND total_exec_time<>prev_total_exec_time)
     OR ` + querystore.EpochBreak("s.", "s.prev_") + `))),
   min(captured_at-w.start_at)>interval '2 minutes'
     OR max(captured_at-w.start_at)<interval '28 minutes'
     OR coalesce(bool_or(captured_at-prev_at>interval '3 minutes'),false),
   sum(count(*)) OVER ()>=$2::bigint
  FROM steps s GROUP BY queryid
 ) r ORDER BY w.slot,r.queryid LIMIT $3`

// History identity is optional on local installs. Hold the same lightweight
// relation lock a SELECT takes so it cannot change between inspection and
// use. Fail if row security would silently hide part of a workload.
const setup = `SET TRANSACTION READ ONLY;
 SET LOCAL search_path=pg_catalog; SET LOCAL TIME ZONE 'UTC';
 SET LOCAL row_security=off;
 SET LOCAL statement_timeout='750ms'; SET LOCAL lock_timeout='65ms';
 LOCK TABLE ONLY sage.query_store IN ACCESS SHARE MODE`

func boundSQL(ctx context.Context, tx pgx.Tx, st histstore.Store) (string, error) {
	if _, err := tx.Exec(ctx, setup); err != nil {
		return "", err
	}
	if pred, _ := st.Bind("{db:q}"); pred == "true" {
		var has bool
		err := tx.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS (
          SELECT FROM pg_catalog.pg_attribute WHERE attrelid='sage.query_store'::regclass
           AND attname='database_id' AND NOT attisdropped)`).Scan(&has)
		if err != nil {
			return "", err
		}
		if has {
			return strings.Replace(counters, "{db:q}", "q.database_id IS NULL", 1), nil
		}
	}
	return counters, nil
}

type counter struct {
	firstCalls, lastCalls int64
	firstMS, lastMS       float64
	epoch                 *time.Time
	samples               int
	broken, gaps          bool
}

type period map[int64]counter

func readPeriods(ctx context.Context, st histstore.Store, starts []time.Time) ([]period, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx, err := st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sql, err := boundSQL(ctx, tx, st)
	if err != nil {
		return nil, err
	}
	rows, err := st.WithDB(tx).Query(ctx, sql, starts, maxRowsPerInterval+1, maxGroups)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]period, len(starts))
	for i := range out {
		out[i] = make(period)
	}
	for rows.Next() {
		var slot int
		var id int64
		var c counter
		var excessRows, excessGroups bool
		err = rows.Scan(&slot, &id, &c.firstCalls, &c.lastCalls, &c.firstMS, &c.lastMS,
			&c.epoch, &c.samples, &c.broken, &c.gaps, &excessRows, &excessGroups)
		if err != nil {
			return nil, err
		}
		if excessRows || excessGroups {
			return nil, errLimit
		}
		out[slot-1][id] = c
	}
	return out, rows.Err()
}

// Never return raw PostgreSQL errors, SQL, settings or parameters to a client.
func explain(err error) string {
	const timeout = "The history read timed out. Retry when the database is less busy."
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, errLimit):
		return "The workload exceeds the comparison limit. Inspect query history directly."
	case errors.Is(err, context.Canceled):
		return "The history read was cancelled. Reopen to retry."
	case errors.Is(err, context.DeadlineExceeded):
		return timeout
	case errors.As(err, &pg):
		switch pg.Code {
		case "55P03", "57014":
			return timeout
		case "42501":
			return "Check the history reader's permissions and row access policy."
		case "42P01", "42703", "3F000":
			return "Check the history schema for query-store samples and statistics epochs."
		}
	}
	return "Could not read query history. Check the history store connection and retry."
}
