package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// The model gets transaction-local virtual views. No public schema changes,
// raw queries, database identifiers, text, plans or application values.
// Stop one row past the source ceiling and discard the whole result on overflow.
const hourlyView = `
 SELECT q.hour,q.calls,q.exec_ms,q.shared_blks_read,q.temp_blks_written,q.rows,
 q.epoch_break AS reset,q.pairs>0 AND NOT q.epoch_break AND
 q.exec_ms<'Infinity'::float8 AS usable
 FROM sage.query_rollup_hourly q,win WHERE {scope} AND q.hour>=win.start_at
 AND q.hour<win.end_at LIMIT 16385
 ), review_hourly AS MATERIALIZED (
 SELECT hour, (extract(epoch FROM (win.end_at-hour))/3600)::int AS hours_ago,
 sum(calls) AS calls, sum(exec_ms) AS exec_ms, sum(exec_ms)/nullif(sum(calls),0) AS mean_ms,
 sum(shared_blks_read) AS reads,sum(temp_blks_written) AS temp_writes,sum(rows) AS rows_returned
 FROM source_rows,win WHERE usable GROUP BY hour,win.end_at
 )`

const coverageView = `
 SELECT q.hour,q.db_exec_ms,q.sampled_exec_ms,q.sampled_queryids,q.snapshots,q.epoch_breaks,
 q.epoch_breaks>0 AS reset,
 (q.db_exec_ms IS NULL OR q.db_exec_ms<'Infinity'::float8) AND
 (q.sampled_exec_ms IS NULL OR q.sampled_exec_ms<'Infinity'::float8) AS usable
 FROM sage.query_rollup_coverage q,win WHERE {scope} AND q.hour>=win.start_at
 AND q.hour<win.end_at LIMIT 16385
 ), review_coverage AS MATERIALIZED (
 SELECT hour, (extract(epoch FROM (win.end_at-hour))/3600)::int AS hours_ago,
 db_exec_ms,sampled_exec_ms,sampled_queryids,snapshots,epoch_breaks
 FROM source_rows,win WHERE usable
 )`

const historyWindow = `/* pg_sage review_telemetry_v1 */
 WITH win AS (SELECT date_trunc('hour',now())-make_interval(hours=>$1::int) AS start_at,
 date_trunc('hour',now()) AS end_at), source_rows AS MATERIALIZED (`

// Coverage describes the scoped inputs before the model's own predicate.
// The digest identifies that exact ordered snapshot, even after retention.
const historyCoverage = `
 SELECT (SELECT count(*)>16384 FROM source_rows),jsonb_build_object(
 'start',(SELECT start_at FROM win),'end',(SELECT end_at FROM win),
 'observed_hours',count(*),'first_observed',min(hour),'last_observed',max(hour),
 'missing_hours_ago',ARRAY(SELECT h FROM generate_series(1,$1::int) h
 EXCEPT SELECT hours_ago FROM %s ORDER BY 1),
 'reset_rows',(SELECT count(*) FROM source_rows WHERE reset),
 'excluded_rows',(SELECT count(*) FROM source_rows WHERE NOT usable),
 'input_sha256',encode(sha256(convert_to(
 coalesce(jsonb_agg(v ORDER BY v.hours_ago)::text,'[]'),'UTF8')),'hex')
 ) || %s FROM %s v`

const summaryResult = `jsonb_build_object('calls',sum(calls),
 'mean_ms',sum(exec_ms)/nullif(sum(calls),0),'formula','sum(exec_ms) / sum(calls)')`

// Local and shared history can coexist after a placement change. Local reads
// require NULL explicitly, since the ordinary monitored {db:q} binds to true.
// The meta store appends its member ID after the statement's own arguments.
func scopeRollup(template string, scoped bool) string {
	scope := "q.database_id IS NULL"
	if scoped {
		scope = "{db:q}"
	}
	return strings.Replace(template, "{scope}", scope, 1)
}

func (q historyQuery) statement(scoped bool) string {
	view := hourlyView
	if q.view == "review_coverage" {
		view = coverageView
	}
	statement := historyWindow + scopeRollup(view, scoped)
	result := summaryResult
	if q.fields != "" {
		// All fragments come from the parsed grammar. Filter values and the
		// monitored database id are bind arguments. Never concatenate q.canonical.
		statement += fmt.Sprintf(`, selected AS MATERIALIZED (
 SELECT %s FROM %s %s %s LIMIT %d)`, q.fields, q.view, q.predicate, q.sort, q.limit+1)
		result = fmt.Sprintf(`jsonb_build_object('truncated',(SELECT count(*)>%d FROM selected),
 'rows',coalesce((SELECT jsonb_agg(r) FROM (SELECT * FROM selected LIMIT %d) r),'[]'))`,
			q.limit, q.limit)
	}
	return statement + fmt.Sprintf(historyCoverage, q.view, result, q.view)
}

func (e *episode) history(ctx context.Context, q historyQuery) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st := histstore.Resolve(e.Pool)
	tx, err := st.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, `SET TRANSACTION READ ONLY; SET LOCAL statement_timeout='4s';
 SET LOCAL lock_timeout='500ms'; SET LOCAL TIME ZONE 'UTC';
 SET LOCAL search_path=pg_catalog; SET LOCAL max_parallel_workers_per_gather=0`); err != nil {
		return nil, err
	}
	var overflow bool
	var data json.RawMessage
	args := append([]any{q.hours}, q.args...)
	row := st.WithDB(tx).QueryRow(ctx, q.statement(st.Scoped()), args...)
	if err = row.Scan(&overflow, &data); err != nil {
		return nil, err
	}
	if overflow {
		return nil, fmt.Errorf("review history source exceeds 16384 rows: %w", ErrBudget)
	}
	receipt := q.receipt()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err = decoder.Decode(&receipt); err != nil {
		return nil, err
	}
	doc, err := json.Marshal(receipt)
	if len(doc) > 4000 {
		return nil, ErrBudget
	}
	return doc, err
}
