package analyzer

import (
	"fmt"
	"math"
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

func subIdent(name string) string { return "subscription:" + name }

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

func (c subscriptionCounts) since(old subscriptionCounts) subscriptionCounts {
	if !c.reset.Equal(old.reset) || c.apply < old.apply ||
		c.table < old.table || c.sequence < old.sequence {
		return c // All counters restart together on pg_stat_reset_subscription_stats.
	}
	return subscriptionCounts{apply: c.apply - old.apply, table: c.table - old.table,
		sequence: c.sequence - old.sequence}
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
		last, known := seen[s.Name]
		counts, ok := readSubscriptionCounts(s)
		if !ok {
			if known {
				next[s.Name] = last
			}
			extras.holdOpen("subscription_errors", subIdent(s.Name))
			continue
		}
		next[s.Name] = counts
		delta := counts.since(last)
		switch {
		case s.Enabled && !known:
			extras.holdOpen("subscription_errors", subIdent(s.Name))
		case !s.Enabled && counts.total() > 0, s.Enabled && delta.total() > 0:
			out = append(out, subscriptionErrorFinding(s, counts, delta, known))
		}
	}
	if extras != nil {
		extras.subErrorsSeen = next
	}
	return out
}

func subscriptionErrorFinding(
	s collector.SubscriptionInfo, counts, delta subscriptionCounts, known bool,
) Finding {
	d := subscriptionDetail(s)
	d["error_count"] = counts.total()
	if known {
		d["error_count_delta"] = delta.total()
	}
	f := Finding{
		Category: "subscription_errors", Severity: "warning",
		ObjectType: "subscription", ObjectIdentifier: subIdent(s.Name),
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
	if s.Conflicts != nil {
		d["conflicts"] = s.Conflicts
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

// ruleSubscriptionLag flags an enabled subscription whose last report to
// its publisher (latest_end_time) is older than subscription_lag_minutes,
// or which had no apply worker in this and the previous snapshot (a failed
// worker is restarted within seconds, so one snapshot without one is not
// evidence). An undecided subscription keeps its open finding.
func ruleSubscriptionLag(
	cur, prev *collector.Snapshot, cfg *config.Config, extras *RuleExtras,
) []Finding {
	if !hasSubscriptions(cur, nil) {
		return nil
	}
	limit := subscriptionLagLimit(cfg)
	var out []Finding
	for _, s := range cur.Subscriptions {
		if !s.Enabled {
			continue // subscription_errors owns a disabled subscription
		}
		switch {
		case s.WorkerPID == nil && workerGoneBefore(prev, s.Name):
			out = append(out, subscriptionLagFinding(s, 0, false))
		case s.WorkerPID == nil || s.LatestEndTime == nil:
			extras.holdOpen("subscription_lag", subIdent(s.Name))
		case cur.CollectedAt.Sub(*s.LatestEndTime) >= limit:
			out = append(out, subscriptionLagFinding(s,
				cur.CollectedAt.Sub(*s.LatestEndTime), true))
		}
	}
	return out
}

// workerGoneBefore reports whether prev read the subscription enabled and
// without an apply worker.
func workerGoneBefore(prev *collector.Snapshot, name string) bool {
	if prev == nil || !hasSubscriptions(prev, nil) {
		return false
	}
	for _, s := range prev.Subscriptions {
		if s.Name == name {
			return s.Enabled && s.WorkerPID == nil
		}
	}
	return false
}

func subscriptionLagFinding(s collector.SubscriptionInfo, lag time.Duration,
	worker bool) Finding {
	d := subscriptionDetail(s)
	f := Finding{
		Category: "subscription_lag", Severity: "warning",
		ObjectType: "subscription", ObjectIdentifier: subIdent(s.Name),
		Detail: d, ActionRisk: "moderate",
	}
	if !worker {
		f.Title = fmt.Sprintf("Subscription %s is enabled but has no apply worker", s.Name)
		f.Recommendation = "No apply worker ran in two consecutive snapshots. Check " +
			"the subscriber's log for worker failures, max_logical_replication_workers " +
			"and max_worker_processes, and that the publisher is reachable."
		return f
	}
	d["lag_seconds"] = lag.Seconds()
	f.Title = fmt.Sprintf("Subscription %s last reported to its publisher %s ago",
		s.Name, lag.Round(time.Second))
	f.Recommendation = "The subscriber has not confirmed WAL to its publisher " +
		"recently: check the network path, the publisher's walsender, and the " +
		"apply worker's progress in the subscriber's log."
	return f
}
