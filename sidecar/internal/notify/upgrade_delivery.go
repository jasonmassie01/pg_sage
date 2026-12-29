package notify

import (
	"context"
	"time"
)

// A retirement can commit while the worker waits for its control route.
// Release the route lock before reading the monitored database. Only a
// held or cancelled claim needs another transaction to record its result.
func (d *Dispatcher) upgradeDelivery(ctx context.Context, row OutboxEntry, e Event) string {
	if status := d.guardOpening(ctx, row, e, nil, ""); status != "" {
		return status
	}
	src, status := d.upgradeStatus(ctx, row, e)
	if src != nil && !d.currentUpgradeSource(ctx, row.Database, src) {
		status = "pending"
	}
	if status != "" {
		return d.guardOpening(ctx, row, e, src, status)
	}
	if !row.claimedUntil.IsZero() && !d.clock().Before(row.claimedUntil) {
		return "cancelled" // The next lease owns this entry.
	}
	return ""
}

func (d *Dispatcher) currentUpgradeSource(ctx context.Context, db string,
	src *subscriptionSource) bool {
	current, _ := d.subscriptionSources.Load(db)
	return current == src && src.ctx.Err() == nil && ctx.Err() == nil
}

// Old warnings without a creation instant can only be checked against the route.
func (d *Dispatcher) upgradeStatus(ctx context.Context, row OutboxEntry,
	e Event) (*subscriptionSource, string) {
	if _, stamped := e.Data["finding_created_at"]; !stamped {
		return nil, ""
	}
	r, valid := subscriptionStamp(e)
	object, _ := e.Data["object"].(string)
	if !valid || object == "" || row.Database != eventDatabase(e) ||
		row.DedupKey != findingAlertKey(row.Database, "upgrade_readiness", object) {
		return nil, "cancelled"
	}
	v, _ := d.subscriptionSources.Load(row.Database)
	src, _ := v.(*subscriptionSource)
	if src == nil || src.ctx.Err() != nil {
		return nil, "pending"
	}
	bounded, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	const query = `/* pg_sage */ SELECT EXISTS (
	    SELECT FROM sage.findings WHERE id=$1 AND created_at=$2 AND object_identifier=$3
	      AND category='upgrade_readiness' AND severity=$4 AND status='open')`
	var open bool
	if err := src.pool.QueryRow(bounded, query, r.ID, r.CreatedAt, object, e.Severity).
		Scan(&open); err != nil {
		return src, "pending"
	}
	if !open {
		return src, "cancelled"
	}
	return src, ""
}

// Never consume a transport attempt on unavailable evidence. Cancel only
// the claimed warning. The route remains eligible for the owed retirement.
func (d *Dispatcher) guardUpgradeClaim(ctx context.Context, row OutboxEntry,
	src *subscriptionSource, status *string, now time.Time) ScheduleStep {
	if src != nil && !d.currentUpgradeSource(ctx, row.Database, src) {
		*status = "pending"
	}
	if *status == "" {
		return ScheduleStep{}
	}
	row.Status, row.NextAttemptAt, row.LastError = *status, now, ""
	if *status == "pending" {
		row.NextAttemptAt = now.Add(30 * time.Second)
		row.LastError = "Waiting for the monitored database to confirm this upgrade warning."
	}
	return ScheduleStep{returnClaim: &row}
}
