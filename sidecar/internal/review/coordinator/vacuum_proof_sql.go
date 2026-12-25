package coordinator

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

type vacuumReading struct {
	at, epoch       time.Time
	identity, stats bool
	dead            int64
	tuples          float64
	base            int64
	scale           float64
	maxThreshold    *int64
	automatic       bool
	active, wait    *bool
	lastVacuum      *time.Time
}

// Recheck the bound role, database, history, pack and active owner in the
// same statement. A plain local store with retained fleet rows cannot
// attest to a historical snapshot. Its explicitly NULL-scoped form can.
const vacuumCatalog = `/* pg_sage review_catalog_v1 */
 WITH bound AS MATERIALIZED (
  SELECT i.database_oid FROM sage.review_investigation i
  WHERE i.run_id=$1 AND i.database_name=$2 AND ` + targetBinding + `
   AND i.owner=$4 AND i.revision=$5 AND i.pack_hash=$6
   AND i.state='investigating' AND i.lease_until>now() AND i.deadline>now()
   AND ($3<>0 OR NOT EXISTS (
    SELECT FROM pg_catalog.pg_attribute WHERE attrelid=to_regclass('sage.snapshots')
     AND attname='database_id' AND NOT attisdropped))
 )
 SELECT statement_timestamp(),greatest(d.stats_reset,pg_postmaster_start_time()),
  c.oid IS NOT NULL AND s.relid IS NOT NULL,
  current_setting('track_counts')::boolean AND NOT pg_is_in_recovery()
   AND coalesce(s.n_dead_tup>0 OR s.n_live_tup>0 OR s.n_tup_ins>0 OR s.n_tup_del>0
    OR s.n_tup_upd>0 OR greatest(s.last_vacuum,s.last_autovacuum,s.last_analyze,
      s.last_autoanalyze)>=greatest(d.stats_reset,pg_postmaster_start_time()),false),
  coalesce(s.n_dead_tup,0), coalesce(c.reltuples,-1)::float8,
  coalesce(o.base,current_setting('autovacuum_vacuum_threshold'))::bigint,
  coalesce(o.scale,current_setting('autovacuum_vacuum_scale_factor'))::float8,
  coalesce(o.cap,current_setting('autovacuum_vacuum_max_threshold',true))::bigint,
  current_setting('autovacuum')::boolean AND coalesce(o.enabled::boolean,true),
  CASE WHEN v.workers>0 THEN true WHEN pg_has_role('pg_read_all_stats','USAGE') THEN false END,
  CASE WHEN v.blocked THEN true WHEN v.workers>0 AND v.visible=v.workers
   AND pg_has_role('pg_read_all_stats','USAGE') THEN false END,
  greatest(s.last_vacuum,s.last_autovacuum)
 FROM bound b JOIN pg_catalog.pg_stat_database d ON d.datid=b.database_oid
 LEFT JOIN pg_catalog.pg_namespace n ON n.nspname=$7
 LEFT JOIN pg_catalog.pg_class c ON c.oid=$8 AND c.relnamespace=n.oid AND c.relname=$9
  AND c.relkind='r' AND c.relpersistence IN ('p','u')
 LEFT JOIN pg_catalog.pg_stat_user_tables s ON s.relid=c.oid
 CROSS JOIN LATERAL (
  SELECT max(option_value) FILTER(WHERE option_name='autovacuum_vacuum_threshold') AS base,
   max(option_value) FILTER(WHERE option_name='autovacuum_vacuum_scale_factor') AS scale,
   max(option_value) FILTER(WHERE option_name='autovacuum_vacuum_max_threshold') AS cap,
   max(option_value) FILTER(WHERE option_name='autovacuum_enabled') AS enabled
  FROM pg_catalog.pg_options_to_table(c.reloptions)
 ) o
 CROSS JOIN LATERAL (
  SELECT count(*) workers,count(a.pid) visible,bool_or(a.wait_event_type='Lock') blocked
  FROM pg_catalog.pg_stat_progress_vacuum p
  LEFT JOIN pg_catalog.pg_stat_activity a ON a.datid=p.datid AND a.pid=p.pid
  WHERE p.datid=b.database_oid AND p.relid=c.oid
 ) v`

func (e *episode) readVacuum(ctx context.Context, h vacuumHistory) (vacuumReading, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var r vacuumReading
	bounds := catalogread.FromSafety(e.Config.Safety)
	if bounds.Statement <= 0 || bounds.Statement > 750*time.Millisecond {
		bounds.Statement = 750 * time.Millisecond
	}
	if bounds.Lock <= 0 || bounds.Lock > 75*time.Millisecond {
		bounds.Lock = 75 * time.Millisecond
	}
	tx, err := catalogread.Begin(ctx, e.Pool, bounds)
	if err != nil {
		return r, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SET LOCAL search_path=pg_catalog; SET LOCAL TIME ZONE 'UTC'`)
	if err != nil {
		return r, err
	}
	err = tx.QueryRow(ctx, vacuumCatalog, e.RunID, e.Database, e.historyID(), e.Owner, e.Revision,
		e.Pack, h.schema, h.oid, h.table).Scan(&r.at, &r.epoch, &r.identity, &r.stats, &r.dead,
		&r.tuples, &r.base, &r.scale, &r.maxThreshold, &r.automatic, &r.active, &r.wait, &r.lastVacuum)
	return r, err
}
