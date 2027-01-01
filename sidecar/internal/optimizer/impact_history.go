package optimizer

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/querystore"
	"github.com/pg-sage/sidecar/internal/snapstore"
)

// A rollup assigns a pair to the hour of its later reading. Include
// AnchorLookback before the credited day so even the earliest pair fits.
const priceSpan = 24*time.Hour + querystore.AnchorLookback

// Read at most three adjacent system rows and one catalog cycle. On a
// primary the WAL timestamp is sampled after the heap and index reads.
// Equal epochs around the older cycle make it usable after a restart.
var priceOpeningSQL = `/* pg_sage optimizer */
WITH samples AS MATERIALIZED (
    SELECT s.collected_at AS at, (s.data->>'wal_read_at')::timestamptz AS finish,
           CASE WHEN (s.data->'relation_continuity'->>'at')::timestamptz = s.collected_at
                THEN (s.data->>'relation_stats_epoch')::timestamptz END AS epoch,
           coalesce((s.data->>'is_replica')::boolean,false) AS replica
      FROM sage.snapshots s
     WHERE {db:s} AND s.category = 'system' AND s.collected_at BETWEEN $1 AND $2
     ORDER BY s.collected_at DESC, s.id DESC LIMIT 3
), paired AS (
    SELECT *, lag(epoch) OVER w AS previous, lag(replica) OVER w AS was_replica,
           lag(finish) OVER w AS earlier FROM samples WINDOW w AS (ORDER BY at)
), baseline AS (
    SELECT * FROM paired WHERE finish BETWEEN at AND $2
     ORDER BY at DESC LIMIT 1
)
SELECT b.finish, b.epoch, t.category, ` + snapstore.DataSQL("t") + `
  FROM baseline b JOIN sage.snapshots t ON t.collected_at = b.at
 WHERE {db:t} AND t.category IN ('tables','indexes','partitions')
   AND NOT b.replica AND NOT b.was_replica AND b.previous = b.epoch AND b.earlier < b.at
 LIMIT 4`

// All candidates on one published snapshot share one bounded history read.
// The previous snapshot is discarded once the deltas have been computed.
type priceCache struct {
	mu     sync.Mutex
	latest *priceReading
}

type priceReading struct {
	source, delta *collector.Snapshot
	database      int
	cutoff        time.Time
	once          sync.Once
	err           error
}

func (p *priceCache) reading(s *collector.Snapshot, id int, at time.Time) *priceReading {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.latest
	if r == nil || s != r.source || id != r.database || !r.cutoff.Equal(at) {
		r = &priceReading{source: s, database: id, cutoff: at}
		p.latest = r
	}
	return r
}

func (r *priceReading) observe(ctx context.Context, store histstore.Store) {
	opening, err := readPriceOpening(ctx, store, r.cutoff)
	if err != nil {
		r.err = err
		return
	}
	s := r.source
	if opening == nil || !opening.System.RelationStatsEpoch.Equal(s.System.RelationStatsEpoch) {
		return
	}
	// Work on a copy. Published counters and the short window are immutable.
	d := &collector.Snapshot{
		CollectedAt: s.CollectedAt, System: s.System,
		Tables: slices.Clone(s.Tables), Indexes: s.Indexes,
		Partitions: s.Partitions, PartitionedIndexes: s.PartitionedIndexes,
		Unavailable: s.Unavailable,
	}
	opening.ObserveRelations(nil)
	d.ObserveRelations(opening)
	r.delta = d
}

func readPriceOpening(ctx context.Context, store histstore.Store, at time.Time,
) (*collector.Snapshot, error) {
	rows, err := store.Query(ctx, priceOpeningSQL, at.Add(-querystore.AnchorLookback), at)
	if err != nil {
		return nil, fmt.Errorf("read optimizer opening counters: %w", err)
	}
	defer rows.Close()
	var s collector.Snapshot
	targets := map[string]any{"tables": &s.Tables, "indexes": &s.Indexes,
		"partitions": &s.Partitions}
	for rows.Next() {
		var category string
		var raw []byte
		if err := rows.Scan(&s.CollectedAt, &s.System.RelationStatsEpoch, &category, &raw); err != nil {
			return nil, fmt.Errorf("read optimizer opening sample: %w", err)
		}
		if targets[category] == nil || raw == nil {
			return nil, nil // duplicate category or unreadable delta
		}
		if err := json.Unmarshal(raw, targets[category]); err != nil {
			return nil, fmt.Errorf("decode optimizer %s counters: %w", category, err)
		}
		delete(targets, category)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan optimizer opening samples: %w", err)
	}
	if len(targets) != 0 {
		return nil, nil
	}
	return &s, nil
}

// Price the same 24 hours that back the savings. Bounds can include
// edge activity. Charge all those writes to this day rather than spread
// them over additional time with no credited query work.
func (o *Optimizer) dayPrice(ctx context.Context, tc TableContext, spec IndexSpec,
	c plannerCosts, end time.Time) float64 {
	s := tc.source
	if s == nil || s.System.IsReplica || tc.writeDays < minimumWriteDays ||
		s.CollectedAt.Before(end) || tc.writeSince.IsZero() {
		return -1
	}
	cutoff := end.Add(-priceSpan)
	if tc.writeSince.After(cutoff) {
		store := histstore.Resolve(o.pool)
		r := o.daily.reading(s, store.DatabaseID(), cutoff)
		r.once.Do(func() {
			bounded, cancel := context.WithTimeout(ctx, o.catalogTimeouts.Statement)
			defer cancel()
			r.observe(bounded, store)
		})
		if r.err != nil {
			o.logFn("WARN", "optimizer: daily counters unavailable: %v", r.err)
			return -1
		}
		if r.delta == nil || !tc.takeDailyCounters(r.delta, cutoff) {
			return -1
		}
	}
	tc.writeDays = 1
	return tc.writePrice(nil, spec, c)
}

// Reuse the live checks for ownership, epochs, leaf membership and overflow.
// Keep the current optimizer's size, method and server metadata.
func (tc *TableContext) takeDailyCounters(delta *collector.Snapshot, cutoff time.Time) bool {
	for _, ts := range delta.Tables {
		if ts.SchemaName != tc.Schema || ts.RelName != tc.Table {
			continue
		}
		d := baseContext(delta, ts, nil, tc.IsPartitioned)
		if d.writeSince.After(cutoff) || d.writeDays < 1 ||
			!tc.source.ObservedSince(ts.RelID, d.writeSince) {
			return false
		}
		tc.inserts, tc.updates, tc.hot = d.inserts, d.updates, d.hot
		tc.leafHOTEntries = d.leafHOTEntries
		return true
	}
	return false
}
