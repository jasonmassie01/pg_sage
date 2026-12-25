package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/histstore"
)

// Require exactly one key and a catalogued topic. Never accept a database,
// identifier, expression, or SQL fragment from untrusted evidence.
var topicArgs = regexp.MustCompile(
	`^\s*\{\s*"topic"\s*:\s*"(vacuum|locks|index_usage|regression)"\s*\}\s*$`)

var liveReads = map[string]string{
	"locks": `/* pg_sage review_catalog_v1 */
 SELECT jsonb_build_object('sessions',count(*),'waiting_for_lock',count(*) FILTER
 (WHERE wait_event_type='Lock'),'oldest_xact_seconds',floor(extract(epoch
 FROM now()-min(xact_start)))) FROM pg_catalog.pg_stat_activity
 WHERE datname=current_database() AND pid<>pg_backend_pid()`,
	"vacuum": `/* pg_sage review_catalog_v1 */
 SELECT jsonb_build_object('tables',count(*),'estimated_dead_rows',sum(n_dead_tup),
 'vacuumed_tables',count(last_autovacuum),'active_workers',(SELECT count(*)
 FROM pg_catalog.pg_stat_progress_vacuum WHERE datname=current_database()))
 FROM pg_catalog.pg_stat_user_tables WHERE schemaname<>'sage'`,
	"index_usage": `/* pg_sage review_catalog_v1 */
 SELECT jsonb_build_object('indexes',count(*),'cumulative_scans',sum(idx_scan),
 'zero_local_scans',count(*) FILTER(WHERE idx_scan=0),
 'stats_reset',(SELECT stats_reset FROM pg_catalog.pg_stat_database
 WHERE datname=current_database()),'replica_usage','unknown')
 FROM pg_catalog.pg_stat_user_indexes WHERE schemaname<>'sage'`,
}

// Compare only the measured query selected by this episode, never a model id.
const matchedSQL = `/* pg_sage review_telemetry_v1 */
 SELECT jsonb_build_object('hours',count(*),'calls',sum(q.calls),
 'mean_ms',sum(q.exec_ms)/nullif(sum(q.calls),0),
 'rows_per_call',sum(q.rows)/nullif(sum(q.calls),0),
 'temp_blocks_per_call',sum(q.temp_blks_written)/nullif(sum(q.calls),0),
 'plan_count',count(distinct nullif(q.plan_hash,'')),
 'requested_hours',24,'end_utc',$2::timestamptz,
 'completed_pair',CASE WHEN count(*) FILTER (WHERE
  q.hour>=$2-interval '2 hours' AND q.calls>=10 AND q.exec_ms>=0)=2
  THEN jsonb_agg(jsonb_build_object('start_utc',q.hour,'calls',q.calls,
   'exec_ms',q.exec_ms,'mean_ms',q.exec_ms/q.calls) ORDER BY q.hour)
   FILTER (WHERE q.hour>=$2-interval '2 hours') END,
 'formula','sum over qualifying hourly rows divided by total calls')
 FROM sage.query_rollup_hourly q WHERE {scope} AND q.queryid=$1
 AND q.hour>=$2::timestamptz-interval '24 hours' AND q.hour<$2
 AND NOT q.epoch_break AND q.calls>0 AND q.pairs>0 AND q.exec_ms<'Infinity'::float8`

func (e *episode) probeTool() func(context.Context, json.RawMessage) (agentloop.Output, error) {
	var seq atomic.Int64
	return func(ctx context.Context, raw json.RawMessage) (agentloop.Output, error) {
		if len(raw) > 128 {
			return agentloop.Output{}, agentloop.ErrInvalidArgs
		}
		m := topicArgs.FindSubmatch(raw)
		if m == nil {
			return agentloop.Output{}, agentloop.ErrInvalidArgs
		}
		topic := string(m[1])
		release, err := e.acquireRead(ctx)
		if err != nil {
			return agentloop.Output{}, agentloop.Abort(err)
		}
		defer release()
		start := time.Now()
		name := fmt.Sprintf("probe_%d", seq.Add(1))
		result, err := e.readProbe(ctx, topic)
		if err != nil || ctx.Err() != nil {
			why := "probe unavailable"
			if s := e.recordReadFailure(ctx, start, name, why, err, topic); s != nil {
				return agentloop.Output{}, agentloop.Abort(s)
			}
			return agentloop.Output{}, fmt.Errorf("%s evidence unavailable", topic)
		}
		profile := "review_catalog_v1"
		if topic == "regression" {
			profile = "review_telemetry_v1"
		}
		doc, err := json.Marshal(map[string]any{"topic": topic, "observed_at": start.UTC(),
			"profile": profile, "scope": "current database", "values": result})
		if err != nil {
			return agentloop.Output{}, err
		}
		if err = e.stage(ctx, start, name, "done", profile, json.RawMessage(doc)); err != nil {
			return agentloop.Output{}, agentloop.Abort(err)
		}
		ev := &agentloop.Evidence{ID: fmt.Sprintf("review/%d/%d/%s", e.RunID, e.Revision, name),
			Digest: fmt.Sprintf("%x", sha256.Sum256(doc)), Label: topic + " aggregate", Text: string(doc)}
		return agentloop.Output{Status: "ok", Text: ev.Text, Evidence: ev}, nil
	}
}

func (e *episode) checkOwner(ctx context.Context) error {
	var ok bool
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(
   SELECT 1 FROM sage.review_investigation WHERE `+owns+`)`,
		e.RunID, e.Owner, e.Revision, e.Database).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrFence
	}
	return nil
}

func (e *episode) readProbe(ctx context.Context, topic string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st := histstore.Resolve(e.Pool)
	var tx pgx.Tx
	var err error
	if topic == "regression" {
		if e.Discovery.To == nil {
			return json.RawMessage(`{"status":"needs_hourly_observations"}`), nil
		}
		tx, err = st.Begin(ctx)
	} else {
		tx, err = e.Pool.Begin(ctx)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SET TRANSACTION READ ONLY; SET LOCAL statement_timeout='4s';
  SET LOCAL lock_timeout='500ms'; SET LOCAL TIME ZONE 'UTC';
  SET LOCAL search_path=pg_catalog`); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if topic == "regression" {
		id, parseErr := strconv.ParseInt(e.Discovery.QueryID, 10, 64)
		if parseErr != nil || id == 0 {
			return nil, agentloop.ErrInvalidArgs
		}
		stmt := scopeRollup(matchedSQL, st.Scoped())
		err = st.WithDB(tx).QueryRow(ctx, stmt, id, *e.Discovery.To).Scan(&raw)
	} else if q, ok := liveReads[topic]; ok {
		err = tx.QueryRow(ctx, q).Scan(&raw)
	} else {
		return nil, agentloop.ErrInvalidArgs
	}
	if err == nil && len(raw) > 4096 {
		return nil, ErrBudget
	}
	return raw, err
}
