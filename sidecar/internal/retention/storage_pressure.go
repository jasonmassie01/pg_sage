package retention

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/partition"
)

// The shared history store has its own aggregate cap. One tenant's usage
// must never authorize dropping a partition shared by several tenants.
func (c *Cleaner) localBudget() bool {
	return c.cfg.SelfBudget.StorageMB > 0 && !c.storeMode && !c.historyElsewhere()
}

// Keep the normal one-batch rate at the default maintenance cadence.
// A database monitored more often should not incur a full batch every
// few seconds. Keep a small minimum so pressure still makes progress.
func pressureBatch(seconds int) int {
	normal := int(config.DefaultAnalyzerInterval / time.Second)
	if seconds <= 0 || seconds >= normal {
		return batchSize
	}
	return max(128, batchSize*seconds/normal)
}

// Keep the existing age-based expiry and all of its dependency checks.
// This additional size pass may only touch these four kinds of telemetry.
// A disabled expiry is an explicit instruction to leave that history alone.
func (c *Cleaner) pressureRules() []purgeRule {
	enabled := map[string]purgeRule{}
	for _, r := range c.rules() {
		if r.days > 0 {
			enabled[r.table] = r
		}
	}
	var rules []purgeRule
	for _, entry := range []struct {
		name string
		days int
	}{
		{"query_store", 7}, {"explain_cache", 30}, {"snapshots", 7},
		{"query_rollup_hourly", 14}, {"snapshots", 2},
	} {
		if r, ok := enabled[entry.name]; ok {
			r.days = entry.days
			if r.partitioned == nil {
				r.batch = pressureBatch(c.cfg.Analyzer.IntervalSeconds)
				r.oldestFirst = true
			}
			rules = append(rules, r)
		}
	}
	return rules
}

// Daily sample partitions are removed whole. Discount dead rows awaiting
// vacuum in ordinary tables and count the files when no statistics exist.
// pg_database_size is relatively expensive. Defer it until the schema is
// large enough to reach the minimum limit or the user's lower explicit cap.
const historySizeSQL = `/* pg_sage retention */
 WITH rels AS (
  SELECT c.oid,pg_catalog.pg_total_relation_size(c.oid) AS bytes,
   pg_catalog.pg_stat_get_live_tuples(c.oid)::numeric AS live,
   pg_catalog.pg_stat_get_dead_tuples(c.oid)::numeric AS dead
  FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON c.relnamespace=n.oid
  WHERE n.nspname='sage' AND c.relkind IN ('r','m')
 )
 SELECT coalesce(sum(case when dead>0 then bytes * live / (live+dead)
                  else bytes end),0)::bigint FROM rels`

func (c *Cleaner) historyPressure(ctx context.Context) (int64, error) {
	var used, total int64
	// pg_total_relation_size can queue behind a pending conversion's exclusive lock.
	// Defer the entire size pass rather than trimming from a partial estimate.
	err := pgx.BeginTxFunc(ctx, c.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			const lockLimit = "/* pg_sage retention */ SET LOCAL lock_timeout = '150ms'"
			if _, err := tx.Exec(ctx, lockLimit); err != nil {
				return err
			}
			return tx.QueryRow(ctx, historySizeSQL).Scan(&used)
		})
	if err != nil {
		return 0, fmt.Errorf("measure history size: %w", err)
	}
	lowest := min(config.MinSnapshotCapBytes, c.cfg.SelfBudget.StorageLimit(0))
	if used < lowest {
		return 0, nil
	}
	total, err = c.databaseBytes(ctx, used)
	if err != nil {
		return 0, err
	}
	limit := c.cfg.SelfBudget.StorageLimit(total)
	if used < limit || limit <= 0 || total <= 0 {
		return 0, nil
	}
	return used - limit*9/10, nil
}

const (
	// sizeReadingCurrent is how long a database size counts as current: one
	// analysis cycle at the default interval.
	sizeReadingCurrent = config.DefaultAnalyzerInterval
	// sizeReadingAge is how long it may still show that there is room.
	sizeReadingAge = time.Hour
)

// sizeReading is the last size of the database and when it was read.
type sizeReading struct {
	mu    sync.Mutex
	bytes int64
	at    time.Time
}

func (r *sizeReading) last() (int64, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bytes, r.at
}

func (r *sizeReading) set(bytes int64, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bytes, r.at = bytes, at
}

// databaseBytes is the size of the database. pg_database_size looks at every
// file, so a reading is reused. An older one may only show that used is under
// the limit: old history is never removed because of it.
func (c *Cleaner) databaseBytes(ctx context.Context, used int64) (int64, error) {
	now := c.clock()
	bytes, at := c.size.last()
	age := now.Sub(at)
	room := used < c.cfg.SelfBudget.StorageLimit(bytes)
	if bytes > 0 && age >= 0 &&
		(age < sizeReadingCurrent || room && age < sizeReadingAge) {
		return bytes, nil
	}
	var total int64
	err := c.pool.QueryRow(ctx, `/* pg_sage retention */
  SELECT pg_catalog.pg_database_size(pg_catalog.current_database())`).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("measure database size: %w", err)
	}
	c.size.set(total, now)
	return total, nil
}

func (c *Cleaner) enforceStorage(ctx context.Context, deadline time.Time, stats *RunStats) error {
	if !c.localBudget() || c.capBytes > 0 || !time.Now().Before(deadline) {
		return nil
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	excess, err := c.historyPressure(ctx)
	if err != nil || excess <= 0 {
		return err
	}
	for _, r := range c.pressureRules() {
		if r.partitioned != nil {
			if r.table == "snapshots" && c.cfg.Retention.SnapshotsMaxPct <= 0 {
				continue
			}
			err = c.trimPressureDays(ctx, *r.partitioned, r.days, stats, &excess)
			if err != nil || excess <= 0 {
				return err
			}
			continue
		}
		// One bounded delete. Re-measure next cycle before trimming the next
		// tier so delayed statistics do not cause a cascade of extra deletions.
		sql := purgeSQL(r, "sage."+r.table, r.batch)
		tag, err := c.pool.Exec(ctx, sql, r.days)
		if err != nil {
			return fmt.Errorf("trim %s: %w", r.table, err)
		}
		if n := tag.RowsAffected(); n > 0 {
			stats.count(r.table, n)
			c.logPurged(r, "sage."+r.table, n)
			return nil
		}
	}
	return nil
}

func (c *Cleaner) trimPressureDays(ctx context.Context, t partition.Table, days int,
	stats *RunStats, excess *int64) error {
	parts, err := partition.List(ctx, c.pool, t)
	if err != nil {
		return err
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	for _, p := range parts {
		if *excess <= 0 {
			return nil
		}
		if p.Default || p.History || p.Upper.After(cutoff) {
			continue
		}
		if !c.removable(ctx, t, p, p.Upper) {
			continue
		}
		var bytes int64
		err = c.pool.QueryRow(ctx, `/* pg_sage retention */
   SELECT pg_catalog.pg_total_relation_size(pg_catalog.to_regclass($1))`,
			"sage."+p.Name).Scan(&bytes)
		if err != nil {
			return err
		}
		if err := partition.Drop(ctx, c.pool, t, p); err != nil {
			return err
		}
		stats.Dropped = append(stats.Dropped, p.Name)
		*excess -= bytes
		c.logFn("INFO", "retention: removed sage.%s for the storage budget (%d bytes)", p.Name, bytes)
	}
	return nil
}
