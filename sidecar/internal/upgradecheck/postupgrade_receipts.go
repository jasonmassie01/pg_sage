package upgradecheck

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// The original event can fall off the feed before the next tick. Look for
// unsent receipts in this database. Recovery may finish a stored proposal,
// but only a current event may initiate a new one.
func (p *PostUpgrade) pendingReceipts(ctx context.Context) ([]changefeed.Event, error) {
	ctx, cancel := context.WithTimeout(ctx, p.opts.StatementTimeout)
	defer cancel()
	rows, err := p.opts.Pool.Query(ctx, Tag+`SELECT DISTINCT detail->>'change'
        FROM sage.findings
        WHERE action_log_id IS NULL AND recommended_sql='' AND detail ? 'change' AND (
            (category=$1 AND status='pending_proposal')
            OR (category=$2 AND status='open' AND detail->>'operator_only'='true'
                AND (detail ? 'pending_review' OR detail->>'awaiting_proposal'='true')
                AND EXISTS (SELECT FROM sage.plan p WHERE p.origin='generator'
                    AND p.origin_ref='post_upgrade:' || current_database() || ':' ||
                        substring(object_identifier FROM '^manual upgrade review ([0-9]+)$')))
        )`, PostUpgradeCategory, manualUpgradeCategory)
	if err != nil {
		return nil, fmt.Errorf("post-upgrade plan: read pending receipts: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (changefeed.Event, error) {
		e := changefeed.Event{Kind: changefeed.KindVersionChange}
		err := row.Scan(&e.EventID)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("post-upgrade plan: decode pending receipts: %w", err)
	}
	return events, nil
}

// The database/version lock excludes another producer. Never discard a
// published finding, an owner decision or a draft cited by a committed plan.
func discardUnlinkedDrafts(ctx context.Context, conn *pgxpool.Conn, ch VersionChange) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := conn.Exec(ctx, Tag+`DELETE FROM sage.findings f
        WHERE f.category=$1 AND f.status='pending_proposal' AND f.detail->>'change'=$2
          AND f.recommended_sql='' AND f.action_log_id IS NULL
          AND NOT EXISTS (SELECT FROM sage.plan_step s WHERE s.finding_id=f.id)`,
		PostUpgradeCategory, ch.EventID)
	if err != nil {
		return fmt.Errorf("post-upgrade plan: discard unlinked drafts: %w", err)
	}
	return nil
}
