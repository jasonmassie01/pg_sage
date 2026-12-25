package rolework

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/extschema"
)

// The hourly store combines users with the same query ID. Attribute its
// counts only when a complete, uninterrupted PGSS history identifies one
// owner. Shared statements, incomplete hours and counter gaps abstain.
// database_id IS NULL denotes history on this monitored database.
const dailySQL = `/* pg_sage role memory */ WITH span AS (
    SELECT date_trunc('hour',now(),'UTC') AS stop,
           date_trunc('hour',now(),'UTC') - interval '24 hours' AS start
), covered AS (
    SELECT count(*)=24 AND bool_and(snapshots>0 AND epoch_source='recorded' AND epoch_breaks=0 AND
        coalesce(dealloc_delta,-1)=0) AS ok
    FROM sage.query_rollup_coverage,span
    WHERE database_id IS NULL AND hour>=start AND hour<stop
), daily AS (
    SELECT queryid,sum(calls)::bigint AS calls,
        sum(temp_blks_written)*current_setting('block_size')::bigint AS bytes
    FROM sage.query_rollup_hourly,span
    WHERE database_id IS NULL AND queryid<>0 AND hour>=start AND hour<stop
    GROUP BY queryid HAVING sum(exec_ms)>=60000 AND NOT bool_or(epoch_break)
        AND sum(temp_blks_written)>0 AND sum(calls)>0
), db AS (
    SELECT oid FROM pg_database WHERE datname=current_database()
), live AS (
    SELECT s.queryid,min(s.userid::bigint) AS uid,
           sum(s.calls)::bigint AS calls,
           sum(s.temp_blks_written)*current_setting('block_size')::bigint AS bytes
    FROM %s(false) s JOIN daily d USING(queryid)
    WHERE s.dbid=(SELECT oid FROM db)
    GROUP BY s.queryid HAVING count(DISTINCT s.userid)=1
), top_role AS (
    SELECT uid,array_agg(queryid ORDER BY queryid) AS ids,sum(d.bytes)::bigint AS bytes,
           sum(d.calls)::bigint AS calls,sum(l.calls)::bigint AS all_calls,
           sum(l.bytes)::bigint AS all_bytes
    FROM daily d JOIN live l USING(queryid)
    WHERE l.calls>=d.calls AND l.bytes>=d.bytes
    GROUP BY uid HAVING sum(d.bytes)>=10737418240
    ORDER BY sum(d.bytes) DESC,uid LIMIT 1
), settings AS (
    SELECT s.setrole,s.setdatabase,substr(c,10) AS value
    FROM pg_db_role_setting s CROSS JOIN LATERAL unnest(s.setconfig) c
    WHERE split_part(c,'=',1)='work_mem' AND s.setdatabase IN (0,(SELECT oid FROM db))
), baseline AS (
    SELECT CASE WHEN source NOT IN ('user','database user','client') AND
        NOT EXISTS(SELECT FROM settings WHERE setrole=(SELECT oid FROM pg_roles
            WHERE rolname=session_user)) THEN reset_val END AS value
    FROM pg_settings WHERE name='work_mem'
)
SELECT current_database(),r.rolname::text,r.oid::bigint,current_setting('max_connections')::int,
    coalesce((SELECT value FROM settings WHERE setrole IN (0,r.oid)
      ORDER BY setrole DESC,setdatabase DESC LIMIT 1),(SELECT value FROM baseline)),
    (SELECT value FROM settings WHERE setrole=r.oid AND setdatabase<>0),
    a.ids,a.calls,a.bytes,a.all_calls,a.all_bytes,
    (extract(epoch FROM epoch.stats_reset)*1000000)::bigint,epoch.dealloc
FROM top_role a JOIN pg_roles r ON r.oid=a.uid::oid, %s epoch,span,covered
WHERE covered.ok AND epoch.stats_reset<=span.start AND r.rolcanlogin AND NOT r.rolsuper
 AND r.rolname<>session_user AND r.rolname<>current_user AND cardinality(a.ids)<=128
 AND NOT EXISTS (SELECT FROM sage.action_log
    WHERE outcome IN ('monitoring','interrupted') AND
    before_state->'config_change'->>'kind' IN ('guc','database_guc','role_budget'))`

func query(ctx context.Context, q extschema.Querier, sql string) (string, error) {
	s, err := extschema.Detect(ctx, q)
	if err != nil {
		return "", err
	}
	f, err := extschema.Func(s.Statements, "pg_stat_statements")
	if err != nil {
		return "", err
	}
	info, err := extschema.Rel(s.Statements, "pg_stat_statements_info")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(sql, f, info), nil
}

func Read(ctx context.Context, q extschema.Querier, ram int64, limit int) (Proposal, bool, error) {
	if ram <= 0 {
		return Proposal{}, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sql, err := query(ctx, q, dailySQL)
	if err != nil {
		return Proposal{}, false, err
	}
	var x Sample
	var base *string
	err = q.QueryRow(ctx, sql).Scan(&x.Database, &x.Role, &x.OID, &x.Connections, &base, &x.Prior,
		&x.Queries, &x.Calls, &x.Bytes, &x.TotalCalls, &x.TotalBytes, &x.Epoch, &x.Dealloc)
	if errors.Is(err, pgx.ErrNoRows) {
		return Proposal{}, false, nil
	}
	if err != nil {
		return Proposal{}, false, fmt.Errorf("role spill baseline: %w", err)
	}
	if base == nil {
		return Proposal{}, false, nil
	}
	x.PriorKB, _ = Kilobytes(*base)
	p, ok := Offer(x, ram, limit)
	return p, ok, nil
}

// Observe exactly the same statements even if the setting eliminates their
// spills. A reset, eviction or dropped query may never earn credit.
const observeSQL = `/* pg_sage role memory */ WITH live AS (
    SELECT userid,queryid,calls,temp_blks_written FROM %s(false)
    WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
        AND userid=$1::bigint::oid AND queryid=ANY($2::bigint[])
)
SELECT sum(calls)::float8,(sum(temp_blks_written)*current_setting('block_size')::bigint)::float8,
       (extract(epoch FROM e.stats_reset)*1000000)::float8,e.dealloc::float8,
       min(userid::bigint)::float8
FROM live, %s e
GROUP BY e.stats_reset,e.dealloc HAVING count(DISTINCT queryid)=cardinality($2::bigint[])`

func Observe(ctx context.Context, q extschema.Querier, oid int, ids []int64) (map[string]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sql, err := query(ctx, q, observeSQL)
	if err != nil {
		return nil, err
	}
	var calls, bytes, epoch, dealloc, role float64
	if err = q.QueryRow(ctx, sql, oid, ids).Scan(&calls, &bytes, &epoch, &dealloc, &role); err != nil {
		return nil, fmt.Errorf("watch daily role spills: %w", err)
	}
	return map[string]float64{"calls": calls, "bytes": bytes, "epoch": epoch,
		"dealloc": dealloc, "role": role}, nil
}
