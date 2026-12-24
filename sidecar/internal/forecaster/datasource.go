package forecaster

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// DaySystemAgg holds daily aggregated system-level metrics.
type DaySystemAgg struct {
	Day               time.Time
	AvgDBSizeBytes    float64
	MaxDBSizeBytes    float64
	MaxActiveBackends float64
	MaxTotalBackends  float64
	MaxConnections    float64
	// The cache inputs of a closed day (forecast-04): the interval block
	// accesses (blks_hit + blks_read growth between two snapshots,
	// collection-06) summed over the day, and the share that hit
	// shared_buffers, a fraction. The lifetime ratio is not read.
	CacheHitRatio       float64
	CacheBlocksAccessed float64
	// The split checkpoint counters at the day's last snapshot that carried
	// them, and that snapshot's time (forecast-03). Only closed days
	// carry them: today's partial day is unknown, so the newest input does
	// not move with the hour.
	CheckpointsTimed     float64
	CheckpointsRequested float64
	CheckpointsLastAt    time.Time
	// An input is unknown on a day where every snapshot left it null (or,
	// for the size, wrote 0): its value above is then 0 and the rules
	// that read it skip the day (forecast-07). Checkpoints are also
	// unknown on legacy rows without the split and on the current day.
	DBSizeUnknown         bool
	BackendsUnknown       bool
	MaxConnectionsUnknown bool
	CheckpointsUnknown    bool
	// CacheUnknown: no snapshot of the closed day carried interval
	// counters (legacy rows, a stats reset, today), no block was accessed,
	// or (gateCacheDays) fewer than forecaster.cache_min_blocks_per_day.
	CacheUnknown bool
	// The day's system snapshots: how many, and the first and last
	// (forecast-08: closedDays measures the day's coverage from them).
	Samples         int64
	FirstAt, LastAt time.Time
	// The cluster's client sessions at the day's peak and the slots
	// reserved from them, superuser_reserved_connections plus (PG 16+)
	// reserved_connections (forecast-08). HasClientCounts: a snapshot of
	// the day carried both; false on rows written before the collector
	// stored them, so a zero-value day is legacy, never 0 clients.
	MaxClientBackends      float64
	MaxReservedConnections float64
	HasClientCounts        bool
}

// DayQueryAgg holds daily aggregated query volume.
type DayQueryAgg struct {
	Day        time.Time
	TotalCalls float64
	// The day's query snapshots, empty ones included: how many, and the
	// first and last (forecast-08 coverage).
	Samples         int64
	FirstAt, LastAt time.Time
	// CarryCalls is the part of TotalCalls counted at the day's first
	// sample (CarryTo) since the previous sample (CarryFrom, on the day
	// CarryFromDay): closedQueryDays shares it between the days by hours.
	CarryCalls                       float64
	CarryFrom, CarryTo, CarryFromDay time.Time
	// Uncovered marks a closed day that is missing or watched for less
	// than 80% of its hours; it has no calls (closedQueryDays).
	Uncovered bool
}

// Project narrow scalars before grouping. The daily checkpoint pair is the
// lexicographic maximum of (microseconds into day, row id, timed, requested).
// That retains a single complete sample per day even across a reset, instead
// of constructing and sorting two arrays of the whole day's counters.
const systemAggsSQL = `/* pg_sage */
WITH samples AS MATERIALIZED (
    SELECT date_trunc('day', s.collected_at) AS day, s.collected_at, s.id,
           s.collected_at < date_trunc('day', now()) AS closed,
           (s.data->>'db_size_bytes')::bigint AS bytes,
           (s.data->>'active_backends')::int AS active,
           (s.data->>'total_backends')::int AS total,
           (s.data->>'max_connections')::int AS connections,
           (s.data->>'client_backends')::int AS clients,
           (s.data->>'reserved_connections')::int AS reserved,
           s.data->'interval' AS counters,
           s.data->>'checkpoints_timed' AS timed,
           s.data->>'checkpoints_requested' AS requested
      FROM sage.snapshots s
     WHERE {db:s} AND s.category = 'system'
       AND s.collected_at >= date_trunc('day', now()) - make_interval(days => $1)
), daily AS (
    SELECT day, avg(bytes) FILTER (WHERE bytes > 0) AS avg_size,
           max(bytes) FILTER (WHERE bytes > 0) AS max_size,
           max(active) AS max_active, max(total) AS max_total, max(connections) AS max_conns,
           sum((counters->>'blks_accessed')::float8) FILTER (WHERE closed) AS accesses,
           sum((counters->>'blks_accessed')::float8 *
               COALESCE((counters->>'cache_hit_ratio')::float8, 0)) FILTER (WHERE closed) AS hits,
           max(ARRAY[(extract(epoch FROM collected_at - day) * 1000000)::bigint,
                     id, timed::bigint, requested::bigint])
               FILTER (WHERE closed AND timed IS NOT NULL AND requested IS NOT NULL) AS pair,
           max(collected_at)
               FILTER (WHERE closed AND timed IS NOT NULL AND requested IS NOT NULL) AS split_at,
           count(*) AS n, min(collected_at) AS first_at, max(collected_at) AS last_at,
           max(clients) AS max_client, max(reserved) AS max_reserved
      FROM samples
     GROUP BY day
)
SELECT day, avg_size, max_size, max_active, max_total, max_conns, accesses, hits,
       pair[3], pair[4], split_at, n, first_at, last_at, max_client, max_reserved
  FROM daily ORDER BY day`

// QueryDailySystemAggs returns daily system metric aggregates of the
// lookbackDays calendar days before today and of today so far (session
// time zone): the window starts at a day's start, so the oldest day is
// whole whatever the hour (forecast-08). A lookback of 0 or less reads
// nothing.
func QueryDailySystemAggs(
	ctx context.Context,
	pool *pgxpool.Pool,
	lookbackDays int,
) ([]DaySystemAgg, error) {
	if lookbackDays <= 0 {
		return nil, nil
	}
	rows, err := histstore.Resolve(pool).Query(ctx, systemAggsSQL, lookbackDays)
	if err != nil {
		return nil, fmt.Errorf("query system aggs: %w", err)
	}
	defer rows.Close()

	var aggs []DaySystemAgg
	for rows.Next() {
		a, err := scanSystemAgg(rows)
		if err != nil {
			return nil, err
		}
		aggs = append(aggs, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate system aggs: %w", err)
	}
	return aggs, nil
}

// scanSystemAgg reads one day of systemAggsSQL. The size, backend,
// max_connections, cache and checkpoint aggregates are NULL on a day
// where no snapshot measured them (checkpoints: no split row of a closed
// day; cache: no interval counters on a closed day); such an input is
// marked unknown, not failed.
func scanSystemAgg(rows pgx.Rows) (DaySystemAgg, error) {
	var a DaySystemAgg
	var avgSize, maxSize, active, total, maxConns, timed, requested *float64
	var accessed, hits, client, reserved *float64
	var lastAt *time.Time
	if err := rows.Scan(
		&a.Day, &avgSize, &maxSize, &active, &total, &maxConns,
		&accessed, &hits, &timed, &requested, &lastAt,
		&a.Samples, &a.FirstAt, &a.LastAt, &client, &reserved,
	); err != nil {
		return DaySystemAgg{}, fmt.Errorf("scan system agg: %w", err)
	}
	a.AvgDBSizeBytes, a.MaxDBSizeBytes = orZero(avgSize), orZero(maxSize)
	a.DBSizeUnknown = maxSize == nil
	a.MaxActiveBackends, a.MaxTotalBackends = orZero(active), orZero(total)
	a.BackendsUnknown = active == nil && total == nil
	a.MaxConnections = orZero(maxConns)
	a.MaxConnectionsUnknown = maxConns == nil
	a.CacheBlocksAccessed = orZero(accessed)
	a.CacheUnknown = a.CacheBlocksAccessed <= 0 || hits == nil
	if !a.CacheUnknown {
		a.CacheHitRatio = *hits / a.CacheBlocksAccessed
	}
	a.CheckpointsTimed, a.CheckpointsRequested = orZero(timed), orZero(requested)
	a.CheckpointsUnknown = timed == nil || requested == nil || lastAt == nil
	if !a.CheckpointsUnknown {
		a.CheckpointsLastAt = *lastAt
	}
	a.HasClientCounts = client != nil && reserved != nil
	if a.HasClientCounts {
		a.MaxClientBackends, a.MaxReservedConnections = *client, *reserved
	}
	return a, nil
}

func orZero(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// QueryDailyQueryAggs returns daily query call volume aggregates (a
// one-off read: a Forecaster remembers the decoded samples across runs).
func QueryDailyQueryAggs(
	ctx context.Context,
	pool *pgxpool.Pool,
	lookbackDays int,
) ([]DayQueryAgg, error) {
	aggs, err := (&dayHistory{}).queryAggs(ctx, pool, lookbackDays)
	if err != nil {
		return nil, fmt.Errorf("query query aggs: %w", err)
	}
	return aggs, nil
}

// dailyQueryAggs is QueryDailyQueryAggs over the Forecaster's samples.
func (f *Forecaster) dailyQueryAggs(ctx context.Context) ([]DayQueryAgg, error) {
	aggs, err := f.history.queryAggs(ctx, f.pool, f.cfg.LookbackDays)
	if err != nil {
		return nil, fmt.Errorf("query query aggs: %w", err)
	}
	return aggs, nil
}
