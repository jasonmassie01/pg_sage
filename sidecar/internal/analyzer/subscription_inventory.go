package analyzer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

var errInventorySuperseded = errors.New("subscription inventory superseded by another analyzer")

// Load the revision before reading counters. A concurrent change to either
// the counters or findings then prevents this cycle from claiming the row.
// collectedAt always uses the collector clock, including for an empty list.
// The subscriber clock remains authoritative for counters and receipt age.
type subscriptionInventory struct {
	collectedAt time.Time
	readAt      *time.Time
	unavailable bool
	revision    int64
	committed   bool
	superseded  bool
}

func subscriptionCategory(category string) bool {
	return category == "subscription_errors" || category == "subscription_lag"
}

func (a *Analyzer) subscriptionLimit() time.Duration {
	if d := a.catalog().Timeouts.Statement; d > 0 {
		return d
	}
	return config.DefaultQueryTimeoutMs * time.Millisecond
}

func (a *Analyzer) prepareSubscriptions(ctx context.Context, cur *collector.Snapshot) {
	if a.pool == nil {
		return
	}
	e := a.cyclePack()
	limit := a.subscriptionLimit()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	p := &subscriptionChanges{remaining: limit, database: a.databaseName, notify: a.alertsFindings()}
	p.collectedAt = cur.CollectedAt.Truncate(time.Microsecond)
	p.unavailable = !hasSubscriptions(cur, nil)
	p.readAt = cur.SubscriptionsReadAt
	// A collector that started later may have read earlier. Compare source
	// clocks separately, even when the counter totals did not change.
	for _, s := range cur.Subscriptions {
		if s.ReadAt != nil && (p.readAt == nil || s.ReadAt.Before(*p.readAt)) {
			p.readAt = s.ReadAt
		}
	}
	e.subscriptions = p
	err := a.catalog().QueryRow(ctx, `/* pg_sage analyzer */
	    SELECT COALESCE((SELECT revision FROM sage.subscription_inventory WHERE singleton),0)`).
		Scan(&p.revision)
	if err != nil {
		p.loadErr = fmt.Errorf("read subscription inventory revision: %w", err)
		e.missing("subscription history unavailable", "subscription_errors", "subscription_lag")
		return
	}
	if e.disabled["subscription_errors"] || e.disabledRules["subscription_errors"] ||
		p.unavailable {
		return
	}
	prior, err := a.subscriptionObservations(ctx)
	if err != nil {
		p.loadErr = err
	} else {
		a.extras.compareSubscriptions(cur, prior, p)
	}
	if p.loadErr != nil {
		e.missing("subscription history unavailable", "subscription_errors", "subscription_lag")
	}
}

// The first write needs a newer inventory. Subsequent transactions from
// this cycle must still own the exact revision. Rolling back also rolls
// back the revision, so an independent row can proceed after an error.
func (p *subscriptionChanges) transaction(ctx context.Context, pool *pgxpool.Pool,
	write func(context.Context, pgx.Tx) error) error {
	if p.loadErr != nil {
		return p.loadErr
	}
	if p.superseded {
		return errInventorySuperseded
	}
	err := p.boundedWrite(ctx, func(ctx context.Context) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := p.advance(ctx, tx); err != nil {
				return err
			}
			return write(ctx, tx)
		})
	})
	if err == nil {
		p.revision++
		p.committed = true
	} else if errors.Is(err, errInventorySuperseded) {
		p.superseded = true
	}
	return err
}

func (p *subscriptionInventory) advance(ctx context.Context, tx pgx.Tx) error {
	var row pgx.Row
	if p.revision == 0 {
		row = tx.QueryRow(ctx, `/* pg_sage analyzer */
		    INSERT INTO sage.subscription_inventory(singleton, observed_at, revision, read_at)
		    VALUES(true,$1,1,$2) ON CONFLICT (singleton) DO NOTHING RETURNING revision`,
			p.collectedAt, p.readAt)
	} else {
		// A failed read may withdraw advice without moving the subscriber
		// clock. An unstamped empty list still cannot retire a stamped row.
		row = tx.QueryRow(ctx, `/* pg_sage analyzer */
		    UPDATE sage.subscription_inventory SET observed_at=$1, revision=revision+1,
		      read_at=COALESCE($4::timestamptz, read_at)
		    WHERE singleton AND revision=$2
		      AND (observed_at<$1 OR ($3 AND observed_at=$1))
		      AND (read_at IS NULL OR read_at<$4::timestamptz OR ($3 AND read_at=$4)
		           OR ($5 AND $4 IS NULL))
		    RETURNING revision`, p.collectedAt, p.revision, p.committed, p.readAt, p.unavailable)
	}
	var next int64
	if err := row.Scan(&next); errors.Is(err, pgx.ErrNoRows) {
		return errInventorySuperseded
	} else if err != nil {
		return fmt.Errorf("advance subscription inventory: %w", err)
	}
	if next != p.revision+1 {
		return errInventorySuperseded
	}
	return nil
}
