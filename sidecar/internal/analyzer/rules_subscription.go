package analyzer

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

// Why the subscription SQL in detail.manual_sql is never run unattended.
const (
	subSkipApproval   = "skipping a transaction loses its changes on the subscriber"
	subEnableApproval = "re-enabling retries the failing transaction; resolve the " +
		"conflict on the subscriber first"
)

// hasSubscriptions needs this cycle's subscriptions read (none is an empty,
// read category).
func hasSubscriptions(cur, _ *collector.Snapshot) bool {
	return cur.Subscriptions != nil && cur.Available("subscriptions")
}

// hasSlotList needs this cycle's slot read: no slot at all is a reading.
func hasSlotList(cur, _ *collector.Snapshot) bool { return cur.Available("replication") }

// holdOpen records identities of category a rule could not decide this
// cycle; runSnapshotRules keeps their open findings open.
func (e *RuleExtras) holdOpen(category string, idents ...string) {
	if e == nil {
		return
	}
	if e.undecided == nil {
		e.undecided = map[string][]string{}
	}
	e.undecided[category] = append(e.undecided[category], idents...)
}

// takeUndecided returns and clears the identities held open so far.
func (e *RuleExtras) takeUndecided() map[string][]string {
	if e == nil {
		return nil
	}
	out := e.undecided
	e.undecided = nil
	return out
}

// Names are mutable. Older snapshots without an OID can only match by
// name against another legacy snapshot. Never bridge those two namespaces.
func subscriptionKey(s collector.SubscriptionInfo) string {
	if s.OID == 0 {
		return "subscription:" + s.Name
	}
	return "subscription-oid:" + strconv.FormatUint(uint64(s.OID), 10)
}

// Keep each counter so a previous apply error cannot explain a new sync
// failure. Conflicts overlap apply errors and never enter the total.
type subscriptionCounts struct {
	apply, table, sequence int64
	reset                  time.Time
}

func readSubscriptionCounts(s collector.SubscriptionInfo) (subscriptionCounts, bool) {
	var c subscriptionCounts
	if s.ApplyErrorCount == nil {
		return c, false
	}
	c.apply = *s.ApplyErrorCount
	switch {
	case s.SyncErrorCount != nil && s.SyncTableErrorCount == nil && s.SyncSeqErrorCount == nil:
		c.table = *s.SyncErrorCount
	case s.SyncErrorCount == nil && s.SyncTableErrorCount != nil && s.SyncSeqErrorCount != nil:
		c.table, c.sequence = *s.SyncTableErrorCount, *s.SyncSeqErrorCount
	default:
		return c, false
	}
	if s.StatsReset != nil {
		c.reset = *s.StatsReset
	}
	ok := c.apply >= 0 && c.table >= 0 && c.sequence >= 0 &&
		c.table <= math.MaxInt64-c.apply && c.sequence <= math.MaxInt64-c.apply-c.table
	return c, ok
}

func (c subscriptionCounts) total() int64 { return c.apply + c.table + c.sequence }

func (c subscriptionCounts) since(old subscriptionCounts) (subscriptionCounts, bool) {
	if !c.reset.Equal(old.reset) || c.apply < old.apply ||
		c.table < old.table || c.sequence < old.sequence {
		return c, true // All counters restart together on pg_stat_reset_subscription_stats.
	}
	return subscriptionCounts{apply: c.apply - old.apply, table: c.table - old.table,
		sequence: c.sequence - old.sequence}, false
}

// An enabled subscription needs a baseline. Keep an open finding through
// missing observations. A disabled subscription with errors is critical
// even immediately after an analyzer restart.
func ruleSubscriptionErrors(
	cur, _ *collector.Snapshot, _ *config.Config, extras *RuleExtras,
) []Finding {
	if !hasSubscriptions(cur, nil) {
		return nil
	}
	var seen map[string]subscriptionCounts
	if extras != nil {
		seen = extras.subErrorsSeen
	}
	next := make(map[string]subscriptionCounts, len(cur.Subscriptions))
	var out []Finding
	for _, s := range cur.Subscriptions {
		key := subscriptionKey(s)
		last, known := seen[key]
		counts, ok := readSubscriptionCounts(s)
		if !ok {
			if known {
				next[key] = last
			}
			extras.holdOpen("subscription_errors", key)
			continue
		}
		next[key] = counts
		delta, reset := counts.since(last)
		switch {
		case (s.Enabled && !known) || (counts.total() == 0 && (!s.Enabled || reset)):
			// A reset can erase earlier errors on either kind of worker.
			extras.holdOpen("subscription_errors", key)
		case counts.alert(s.Enabled, known, delta):
			out = append(out, subscriptionErrorFinding(s, counts, delta, known, reset))
		}
	}
	if extras != nil {
		extras.subErrorsSeen = next
	}
	return out
}

func (c subscriptionCounts) alert(enabled, known bool, delta subscriptionCounts) bool {
	if enabled {
		return known && delta.total() > 0
	}
	return c.total() > 0
}

func subscriptionErrorFinding(
	s collector.SubscriptionInfo, counts, delta subscriptionCounts, known, reset bool,
) Finding {
	d := subscriptionDetail(s)
	d["error_count"] = counts.total()
	if known {
		d["error_count_delta"] = delta.total()
		d["counters_reset"] = reset
		d["apply_error_count_delta"] = delta.apply
		if s.SyncErrorCount != nil {
			d["sync_error_count_delta"] = delta.table
		} else {
			d["sync_table_error_count_delta"] = delta.table
			d["sync_seq_error_count_delta"] = delta.sequence
		}
	}
	f := Finding{
		Category: "subscription_errors", Severity: "warning",
		ObjectType: "subscription", ObjectIdentifier: subscriptionKey(s),
		Detail: d, ActionRisk: "high_risk",
	}
	cause := delta
	if !s.Enabled {
		f.Severity = "critical"
		cause = counts
	}
	if cause.sequence > 0 || cause.table > 0 {
		return subscriptionSyncFinding(s, f, cause)
	}
	quoted := sanitize.QuoteIdentifier(s.Name)
	if !s.Enabled {
		f.Title = fmt.Sprintf("Subscription %s is disabled after %d errors", s.Name, counts.total())
		d["manual_sql"] = "ALTER SUBSCRIPTION " + quoted + " ENABLE;"
		d[DetailApprovalRequired] = subEnableApproval
		f.Recommendation = "Check why the subscription stopped in the subscriber log. " +
			"Resolve the apply error before re-enabling it by hand with approval."
		return f
	}
	f.Title = fmt.Sprintf("Subscription %s reported new apply errors (%d)", s.Name, delta.apply)
	d["manual_sql"] = "ALTER SUBSCRIPTION " + quoted +
		" SKIP (lsn = '<finish LSN from the subscriber log>');"
	d[DetailApprovalRequired] = subSkipApproval
	f.Recommendation = "Find the failed transaction in the subscriber log and fix the cause. " +
		"Skipping a transaction loses its changes on the subscriber and requires approval."
	return f
}

// Skipping a transaction does not repair synchronization and can lose data.
func subscriptionSyncFinding(
	s collector.SubscriptionInfo, f Finding, c subscriptionCounts,
) Finding {
	var sources []string
	if c.table > 0 {
		sources = append(sources, "table")
	}
	if c.sequence > 0 {
		sources = append(sources, "sequence")
	}
	what := strings.Join(sources, " and ") + " synchronization"
	if c.apply > 0 {
		what += " and transaction apply"
	}
	f.Title = fmt.Sprintf("Subscription %s reported errors during %s", s.Name, what)
	f.Recommendation = "Check the subscriber log for " + what +
		" errors. Verify the affected objects and access on both servers."
	if !s.Enabled {
		f.Title = fmt.Sprintf("Subscription %s is disabled with %s errors", s.Name, what)
		f.Recommendation += " Resolve them before requesting approval to re-enable replication."
	}
	return f
}

func subscriptionDetail(s collector.SubscriptionInfo) map[string]any {
	d := map[string]any{
		"subscription":   s.Name,
		"enabled":        s.Enabled,
		"worker_running": s.WorkerPID != nil,
	}
	if s.OID != 0 {
		d["subscription_oid"] = s.OID
	}
	if s.ReadAt != nil {
		d["read_at"] = s.ReadAt.UTC().Format(time.RFC3339Nano)
	}
	if s.ApplyErrorCount != nil {
		d["apply_error_count"] = *s.ApplyErrorCount
	}
	if s.SyncErrorCount != nil {
		d["sync_error_count"] = *s.SyncErrorCount
	}
	if s.SyncTableErrorCount != nil {
		d["sync_table_error_count"] = *s.SyncTableErrorCount
	}
	if s.SyncSeqErrorCount != nil {
		d["sync_seq_error_count"] = *s.SyncSeqErrorCount
	}
	if s.StatsReset != nil {
		d["stats_reset"] = s.StatsReset.UTC().Format(time.RFC3339Nano)
	}
	if s.Conflicts != nil {
		d["conflicts"] = s.Conflicts
	}
	if s.LastMsgReceiptTime != nil {
		d["last_msg_receipt_time"] = s.LastMsgReceiptTime.UTC().Format(time.RFC3339)
	}
	if s.LatestEndLSN != nil {
		d["latest_end_lsn"] = *s.LatestEndLSN
	}
	if s.LatestEndTime != nil {
		d["latest_end_time"] = s.LatestEndTime.UTC().Format(time.RFC3339)
	}
	return d
}

func subscriptionLagLimit(cfg *config.Config) time.Duration {
	m := config.DefaultSubscriptionLagMinutes
	if cfg != nil && cfg.Analyzer.SubscriptionLagMinutes > 0 {
		m = cfg.Analyzer.SubscriptionLagMinutes
	}
	return time.Duration(m) * time.Minute
}

// Measure recent receipt on the subscriber. The publisher's keepalive
// clock is a fallback only. Neither timestamp proves missing acknowledgements.
func ruleSubscriptionLag(
	cur, prev *collector.Snapshot, cfg *config.Config, extras *RuleExtras,
) []Finding {
	if !hasSubscriptions(cur, nil) {
		return nil
	}
	previous := map[string]collector.SubscriptionInfo{}
	var elapsed time.Duration
	if prev != nil && hasSubscriptions(prev, nil) {
		elapsed = cur.CollectedAt.Sub(prev.CollectedAt)
		for _, s := range prev.Subscriptions {
			previous[subscriptionKey(s)] = s
		}
	}
	limit := subscriptionLagLimit(cfg)
	var out []Finding
	for _, s := range cur.Subscriptions {
		if !s.Enabled {
			continue // subscription_errors owns a disabled subscription
		}
		key := subscriptionKey(s)
		old := previous[key]
		readAt, interval := subscriptionTimes(s, old, cur.CollectedAt, elapsed)
		stamp, source := s.LastMsgReceiptTime, "last_msg_receipt_time"
		if stamp == nil {
			stamp, source = s.LatestEndTime, "latest_end_time"
		}
		switch {
		case s.WorkerPID == nil && old.Enabled && old.WorkerPID == nil:
			out = append(out, subscriptionLagFinding(s, 0, ""))
		case s.WorkerPID == nil || stamp == nil || stamp.IsZero() || stamp.After(readAt):
			extras.holdOpen("subscription_lag", key)
		case readAt.Sub(*stamp) >= limit:
			if interval > 0 && interval < limit && subscriptionAdvanced(old, s) {
				continue
			}
			out = append(out, subscriptionLagFinding(s, readAt.Sub(*stamp), source))
		}
	}
	return out
}

// A message can arrive after a cycle begins. Compare against server time at
// the read. Older snapshots have only cycle times. Never mix the two clocks
// to infer an interval of progress across a collector upgrade.
func subscriptionTimes(s, old collector.SubscriptionInfo, cycle time.Time,
	elapsed time.Duration) (time.Time, time.Duration) {
	switch {
	case s.ReadAt == nil && old.ReadAt == nil:
		return cycle, elapsed
	case s.ReadAt == nil:
		return cycle, 0
	case old.ReadAt == nil:
		return *s.ReadAt, 0
	default:
		return *s.ReadAt, s.ReadAt.Sub(*old.ReadAt)
	}
}

// Only valid progress on the same subscription can supersede a stale clock.
// PostgreSQL prints each LSN as two hexadecimal 32-bit words, without padding.
func subscriptionAdvanced(old, cur collector.SubscriptionInfo) bool {
	if !old.Enabled || old.WorkerPID == nil || old.ReceivedLSN == nil || cur.ReceivedLSN == nil {
		return false
	}
	before, ok1 := subscriptionLSN(*old.ReceivedLSN)
	after, ok2 := subscriptionLSN(*cur.ReceivedLSN)
	return ok1 && ok2 && after > before
}

func subscriptionLSN(s string) (uint64, bool) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok || len(hi) > 8 || len(lo) > 8 {
		return 0, false
	}
	h, errH := strconv.ParseUint(hi, 16, 32)
	l, errL := strconv.ParseUint(lo, 16, 32)
	return h<<32 | l, errH == nil && errL == nil
}

func subscriptionLagFinding(s collector.SubscriptionInfo, lag time.Duration,
	source string) Finding {
	d := subscriptionDetail(s)
	f := Finding{
		Category: "subscription_lag", Severity: "warning",
		ObjectType: "subscription", ObjectIdentifier: subscriptionKey(s),
		Detail: d, ActionRisk: "moderate",
	}
	if source == "" {
		f.Title = fmt.Sprintf("Subscription %s is enabled but has no apply worker", s.Name)
		f.Recommendation = "No apply worker ran in two consecutive snapshots. Check " +
			"the subscriber's log for worker failures, max_logical_replication_workers " +
			"and max_worker_processes, and that the publisher is reachable."
		return f
	}
	d["lag_seconds"] = lag.Seconds()
	d["lag_source"] = source
	if source == "last_msg_receipt_time" {
		f.Title = fmt.Sprintf("Subscription %s last received a message %s ago",
			s.Name, lag.Round(time.Second))
	} else {
		f.Title = fmt.Sprintf("Subscription %s has a publisher keepalive timestamp %s old",
			s.Name, lag.Round(time.Second))
	}
	f.Recommendation = "Compare the publisher and subscriber clocks and check the " +
		"network path, the publisher's walsender and the apply worker's progress."
	return f
}
