package collector

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SubscriptionInfo is one logical replication subscription of this
// database: pg_subscription joined to its leader apply worker in
// pg_stat_subscription (market-13). The connection string column, which
// holds the publisher's credentials, is never read.
type SubscriptionInfo struct {
	OID     uint32 `json:"oid,omitempty"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// ReadAt is the subscriber clock at the time of this row's observation.
	ReadAt *time.Time `json:"read_at,omitempty"`
	// The statement start orders inventories even if a worker changes
	// its live receipt while this statement is running.
	inventoryAt *time.Time
	// WorkerPID is the apply worker's pid; nil when no worker runs.
	WorkerPID          *int32     `json:"worker_pid,omitempty"`
	ReceivedLSN        *string    `json:"received_lsn,omitempty"`
	LatestEndLSN       *string    `json:"latest_end_lsn,omitempty"`
	LatestEndTime      *time.Time `json:"latest_end_time,omitempty"`
	LastMsgReceiptTime *time.Time `json:"last_msg_receipt_time,omitempty"`
	// PG15–18 report table synchronization under the original name.
	// PG19 has distinct table and sequence counters. PG14 has none.
	ApplyErrorCount     *int64     `json:"apply_error_count,omitempty"`
	SyncErrorCount      *int64     `json:"sync_error_count,omitempty"`
	SyncTableErrorCount *int64     `json:"sync_table_error_count,omitempty"`
	SyncSeqErrorCount   *int64     `json:"sync_seq_error_count,omitempty"`
	StatsReset          *time.Time `json:"stats_reset,omitempty"`
	// Conflicts are the PG18+ confl_* counters by column name; nil before.
	Conflicts map[string]int64 `json:"conflicts,omitempty"`
}

// The subscriptions statement reads this database's subscriptions (fleet
// mode: one row set per database, through subdbid) and each one's leader
// apply worker: relid IS NULL leaves out table synchronization workers, a
// NULL leader_pid (PG16+, read by name) parallel apply workers. PG19
// identifies the apply worker explicitly by worker_type. Only named
// pg_subscription columns are read: the connection string column is not
// readable by normal roles and holds credentials.
const subscriptionsSelect = sageTag + `
SELECT coalesce(sub.oid,0::oid), coalesce(sub.subname,''), coalesce(sub.subenabled,false),
       w.pid, w.received_lsn::text,
       w.latest_end_lsn::text, w.latest_end_time, w.last_msg_receipt_time,
       clock_timestamp() AS read_at`

const subscriptionsFrom = `
  FROM (SELECT statement_timestamp() AS read_at) observation
  LEFT JOIN pg_subscription sub
    ON sub.subdbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  LEFT JOIN LATERAL (
       SELECT st.pid, st.received_lsn, st.latest_end_lsn, st.latest_end_time,
              st.last_msg_receipt_time
         FROM pg_stat_subscription st
        WHERE st.subid = sub.oid`

const subscriptionsWorkerEnd = `
        ORDER BY st.pid NULLS LAST
        LIMIT 1) w ON true`

// One extra row distinguishes a complete reading from an overflowing catalog.
// Partial output could falsely clear a still-open finding outside the cap.
const subscriptionRowCap = 200

// Read the PG18+ conflict counters by name (NULL before PG18).
const subscriptionsConflicts = `,
       ss.stats_reset,
       (SELECT jsonb_object_agg(e.key, e.value)
          FROM jsonb_each(to_jsonb(ss)) e
         WHERE e.key LIKE 'confl\_%') AS conflicts`

const subscriptionsStatsJoin = `
  LEFT JOIN pg_stat_subscription_stats ss ON ss.subid = sub.oid`

// subscriptionsSQL is the statement for server_version_num version: before
// PG15 there is no pg_stat_subscription_stats, so it is not named.
func subscriptionsSQL(version int) string {
	return subscriptionCatalogSQL(version) + "\n LIMIT 201"
}

func subscriptionCatalogSQL(version int) string {
	worker := " AND st.relid IS NULL AND (to_jsonb(st) ->> 'leader_pid') IS NULL"
	stats := ", NULL::int8, NULL::int8, NULL::int8, NULL::int8, NULL::timestamptz, NULL::jsonb"
	join := ""
	if version >= 150000 {
		syncCols := "ss.sync_error_count, NULL::int8, NULL::int8"
		if version >= 190000 {
			// A sequence worker also has NULL relid and leader_pid.
			worker = " AND st.worker_type = 'apply'"
			syncCols = "NULL::int8, ss.sync_table_error_count, ss.sync_seq_error_count"
		}
		stats = ", ss.apply_error_count, " + syncCols + subscriptionsConflicts
		join = subscriptionsStatsJoin
	}
	return subscriptionsSelect + stats + ", observation.read_at AS inventory_at" +
		subscriptionsFrom + worker + subscriptionsWorkerEnd + join + "\n ORDER BY sub.subname"
}

// The outer join preserves the source time on an empty catalog. OID zero
// cannot identify a real subscription. Never publish it as an observed row.
func (c *Collector) subscriptionSnapshot(ctx context.Context, s *Snapshot) error {
	rows, err := c.subscriptionRows(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 || rows[0].ReadAt == nil || rows[0].inventoryAt == nil {
		return fmt.Errorf("subscriptions: no subscriber timestamp")
	}
	s.SubscriptionsReadAt = rows[0].inventoryAt
	if len(rows) == 1 && rows[0].OID == 0 {
		rows = rows[:0]
	}
	s.Subscriptions = rows
	return nil
}

// The common case needs one bounded statement. On overflow, discard the
// prefix. Stream the complete inventory in pages on a single read-only
// statement snapshot. Both attempts share one elapsed-time budget.
func (c *Collector) subscriptionRows(ctx context.Context) ([]SubscriptionInfo, error) {
	r := c.reader(c.pool)
	if r.Timeouts.Statement > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeouts.Statement)
		defer cancel()
	}
	version := c.Capabilities().PGVersionNum
	rows, err := r.Query(ctx, subscriptionsSQL(version))
	if err != nil {
		return nil, err
	}
	subs, err := scanSubscriptionRows(rows)
	if err != errSubscriptionOverflow {
		return subs, err
	}
	rows, err = r.Query(ctx, subscriptionCatalogSQL(version))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	subs = []SubscriptionInfo{}
	for {
		n := len(subs)
		subs, err = scanSubscriptionPage(rows, subs)
		if err != nil {
			return nil, err
		}
		if len(subs)-n < subscriptionRowCap {
			return subs, nil
		}
	}
}

var errSubscriptionOverflow = fmt.Errorf("subscriptions: more than %d rows, incomplete catalog",
	subscriptionRowCap)

func scanSubscriptionRows(rows pgx.Rows) ([]SubscriptionInfo, error) {
	defer rows.Close()
	subs, err := scanSubscriptionPage(rows, []SubscriptionInfo{})
	if err != nil {
		return nil, err
	}
	if len(subs) == subscriptionRowCap && rows.Next() {
		return nil, errSubscriptionOverflow
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return subs, nil
}

func scanSubscriptionPage(rows pgx.Rows, subs []SubscriptionInfo) ([]SubscriptionInfo, error) {
	for i := 0; i < subscriptionRowCap && rows.Next(); i++ {
		var s SubscriptionInfo
		if err := rows.Scan(&s.OID, &s.Name, &s.Enabled, &s.WorkerPID, &s.ReceivedLSN,
			&s.LatestEndLSN, &s.LatestEndTime, &s.LastMsgReceiptTime, &s.ReadAt,
			&s.ApplyErrorCount, &s.SyncErrorCount, &s.SyncTableErrorCount, &s.SyncSeqErrorCount,
			&s.StatsReset, &s.Conflicts, &s.inventoryAt); err != nil {
			return nil, err
		}
		subs = append(subs, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return subs, nil
}

// replicationHealthSteps are the market-13 categories: subscriptions every
// cycle, the CDC heartbeats only when some are configured. They run after
// the replication read, whose slot list places each heartbeat.
func (c *Collector) replicationHealthSteps() []catalogStep {
	steps := []catalogStep{{name: "subscriptions", run: c.subscriptionSnapshot,
		reset: func(s *Snapshot) { s.Subscriptions, s.SubscriptionsReadAt = nil, nil }}}
	if len(c.heartbeats()) > 0 {
		steps = append(steps, catalogStep{name: "cdc_heartbeats",
			run: func(ctx context.Context, s *Snapshot) error {
				s.CDCHeartbeats = c.collectCDCHeartbeats(ctx, s)
				return nil
			}, reset: func(s *Snapshot) { s.CDCHeartbeats = nil }})
	}
	return steps
}
