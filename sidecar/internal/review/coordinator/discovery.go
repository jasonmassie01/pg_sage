package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// Keep ratio numeric for callers. A measured zero needs an explicit ratio on
// the wire. Older empty discoveries contained a lone recent_exec_ms of zero.
func (d Discovery) MarshalJSON() ([]byte, error) {
	type plain Discovery
	if d.QueryID == "" || d.Calls <= 0 || d.PriorCalls <= 0 || d.PriorExecMS <= 0 {
		d.RecentExecMS = nil
	}
	var ratio *float64
	if d.RecentExecMS != nil {
		ratio = &d.Ratio
	}
	return json.Marshal(struct {
		plain
		Ratio *float64 `json:"ratio,omitempty"`
	}{plain(d), ratio})
}

// review_telemetry_v1 exposes only numeric statistics and one query ID.
// No dynamic SQL, application data, comments, query text or provider input.
// Compare two adjacent completed hours, with a known non-reset epoch. Refuse
// sparse activity instead of treating a zero denominator as an improvement.
// Among regressions, rank the increase in execution time at recent volume.
// Changes in traffic alone do not qualify. Keep ratio as the fallback and
// use the signed query ID to break ties without depending on insertion order.
const compareHours = `/* pg_sage review_telemetry_v1 */
 WITH observed AS (
 SELECT q.queryid,q.hour,q.calls,q.exec_ms,q.epoch_break,q.pairs,
 q.plan_hash,q.rows,q.temp_blks_written,q.shared_blks_read
 FROM sage.query_rollup_hourly q
 WHERE {scope} AND q.hour>=date_trunc('hour',now())-interval '2 hours'
 AND q.hour<date_trunc('hour',now()))
 SELECT n.queryid::text,n.calls::bigint,
  m.ratio,b.hour,n.hour+interval '1 hour',
  coalesce(b.calls,0)::bigint,coalesce(b.exec_ms,0)::float8,n.exec_ms::float8,
  coalesce(b.pairs,0)::bigint,n.pairs::bigint,
  CASE WHEN nullif(n.plan_hash,'') IS NULL OR nullif(b.plan_hash,'') IS NULL THEN 'unknown'
    WHEN n.plan_hash=b.plan_hash THEN 'unchanged' ELSE 'changed' END,
  coalesce(b.rows,0),n.rows,coalesce(b.temp_blks_written,0),n.temp_blks_written,
  coalesce(b.shared_blks_read,0),n.shared_blks_read
 FROM observed n LEFT JOIN observed b ON n.queryid=b.queryid AND n.hour=b.hour+interval '1 hour'
  AND NOT b.epoch_break AND b.calls>=10 AND b.pairs>0 AND b.exec_ms>0
  AND b.exec_ms<'Infinity'::float8
 CROSS JOIN LATERAL (
  SELECT coalesce((n.exec_ms/n.calls)/(b.exec_ms/b.calls),0)::float8 AS ratio
 ) m
 WHERE n.hour=date_trunc('hour',now())-interval '1 hour'
  AND n.queryid<>0 AND NOT n.epoch_break AND n.calls>=10 AND n.pairs>0
  AND n.exec_ms>=0 AND n.exec_ms<'Infinity'::float8
 ORDER BY b.hour DESC NULLS LAST,
  CASE WHEN m.ratio>=2 THEN n.exec_ms-n.calls*(b.exec_ms/b.calls) END DESC NULLS LAST,
  m.ratio DESC,n.queryid LIMIT 1`

func (e *episode) discover(ctx context.Context) (bool, error) {
	start := time.Now()
	// Resume can follow an epoch reset. Only the current read may supply evidence.
	e.Discovery = Discovery{}
	e.ObservedUntil = nil
	if !e.Config.Review.DeepReview.DiscoveryEnabled {
		return false, e.stage(ctx, start, "discovery", "skipped", "discovery disabled", nil)
	}
	if err := e.reserve(ctx, 1, 0); err != nil {
		return false, err
	}
	d, err := queryChange(ctx, histstore.Resolve(e.Pool))
	if errors.Is(err, pgx.ErrNoRows) {
		e.ObservedUntil = d.To
		why := "need two adjacent completed UTC hours with at least ten calls each and no reset"
		return true, e.stage(ctx, start, "discovery", "partial", why, nil)
	}
	if err != nil {
		return false, fmt.Errorf("read review_telemetry_v1: %w", err)
	}
	e.Discovery = d
	p, err := e.pilot(ctx)
	if err != nil {
		return false, err
	}
	if p.Status != "" {
		e.Discovery.Pilot = &p
	}
	return false, e.stage(ctx, start, "discovery", "done", "", e.Discovery)
}

func queryChange(ctx context.Context, st histstore.Store) (Discovery, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := st.Begin(ctx)
	if err != nil {
		return Discovery{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SET TRANSACTION READ ONLY; SET LOCAL statement_timeout='4s';
  SET LOCAL lock_timeout='500ms'; SET LOCAL TIME ZONE 'UTC'`); err != nil {
		return Discovery{}, err
	}
	d := Discovery{Source: "sage.query_rollup_hourly",
		Formula:     "(recent exec_ms / calls) / (prior exec_ms / calls)",
		Alternative: "Parameter mix or contention can change the mean without a plan change.",
		Followup:    "Compare plan hashes and lock waits over matched workload periods."}
	c := &Contrast{}
	d.Contrast = c
	err = st.WithDB(tx).QueryRow(ctx, scopeRollup(compareHours, st.Scoped())).Scan(
		&d.QueryID, &d.Calls, &d.Ratio, &d.From, &d.To, &d.PriorCalls,
		&d.PriorExecMS, &d.RecentExecMS, &d.PriorPairs, &d.RecentPairs,
		&c.Plan, &c.PriorRows, &c.RecentRows, &c.PriorTemp, &c.RecentTemp, &c.PriorReads, &c.RecentReads)
	if err == nil && d.From == nil {
		// One valid hour is progress, never a measured comparison.
		return Discovery{To: d.To}, pgx.ErrNoRows
	}
	return d, err
}
