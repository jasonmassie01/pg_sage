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
	rows, err := p.opts.Pool.Query(ctx, Tag+`SELECT DISTINCT
        coalesce(detail#>>'{pending_review,detail,change}', detail->>'change')
        FROM sage.findings f
        WHERE action_log_id IS NULL AND detail ? 'change' AND (
            (category=$1 AND status='pending_proposal' AND recommended_sql='')
            OR (category=$1 AND (`+orphanedCitation+`))
            OR (category=$1 AND f.acted_on_at IS NULL AND EXISTS (
                SELECT FROM sage.plan_step s JOIN sage.plan p ON p.id=s.plan_id
                WHERE s.finding_id=f.id AND p.origin='generator' AND (
                    (f.status='open' AND p.status IN
                        ('rejected','cancelled','voided','completed','reverted'))
                    OR (p.status='proposed' AND p.pause_reason=''
                        AND NOT (`+currentStep+`)))))
            OR (category=$2 AND status='open' AND recommended_sql=''
                AND detail->>'operator_only'='true'
                AND `+unsettledReview+` AND (NOT (detail ? 'proposal_id')
                  OR detail ? 'pending_review' OR detail->>'awaiting_proposal'='true'
                  OR NOT EXISTS (SELECT FROM sage.plan p
                      WHERE p.id=(f.detail->>'proposal_id')::bigint
                        AND p.status IN ('proposed','approved','running','halted'))))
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

// 2.7.1 published suggestions before storing the plan. Retain historical
// rows. Only retire the producer's exact generated identities and statements
// when no step, queue entry, action or user decision depends on the finding.
const orphanedCitation = `
    f.status='open' AND f.acted_on_at IS NULL AND f.action_log_id IS NULL
    AND f.rollback_sql='' AND f.suppressed_until IS NULL AND (
        (f.object_type='table'
         AND f.recommended_sql IN ('ANALYZE '||(f.detail->>'table'),
                                   'ANALYZE ONLY '||(f.detail->>'table'))
         AND f.object_identifier='analyze '||(f.detail->>'table')||' '||
             substring(f.detail->>'change' FROM '->([0-9]+)@')||'/'||
             (f.detail->>'analyze_dbid')||'/'||(f.detail->>'analyze_relid')||'/'||
             (f.detail->>'analyze_node'))
        OR (f.object_type='index' AND starts_with(f.recommended_sql,'REINDEX INDEX CONCURRENTLY ')
         AND f.object_identifier='reindex '||
             substr(f.recommended_sql,length('REINDEX INDEX CONCURRENTLY ')+1)||' '||
             substring(f.detail->>'change' FROM '->([0-9]+)@')||'/'||
             (f.detail#>>'{upgrade_index,database_oid}')||'/'||
             (f.detail#>>'{upgrade_index,relation_oid}')||'/'||
             (f.detail#>>'{upgrade_index,relfilenode}'))
    )
    AND NOT EXISTS (SELECT FROM sage.plan_step s WHERE s.finding_id=f.id)
    AND NOT EXISTS (SELECT FROM sage.action_queue q WHERE q.finding_id=f.id)
    AND NOT EXISTS (SELECT FROM sage.action_log a WHERE a.finding_id=f.id)`

const clearUnlinked = `WITH retired AS (
        UPDATE sage.findings f SET status='resolved', resolved_at=now(), recommended_sql='',
            detail=detail || jsonb_build_object('resolved_reason','proposal_not_stored',
                'resolution','identity_retired')
        WHERE category=$1 AND ` + sameDestination + ` AND ` + orphanedCitation + `
        RETURNING coalesce(f.detail->>'table',f.object_identifier) AS name
    ), drafts AS (
        DELETE FROM sage.findings f
        WHERE f.category=$1 AND f.status='pending_proposal' AND ` + sameDestination + `
          AND f.recommended_sql='' AND f.action_log_id IS NULL
          AND f.acted_on_at IS NULL
          AND NOT EXISTS (SELECT FROM sage.action_queue q WHERE q.finding_id=f.id)
          AND NOT EXISTS (SELECT FROM sage.action_log a WHERE a.finding_id=f.id)
          AND NOT EXISTS (SELECT FROM sage.plan_step s WHERE s.finding_id=f.id)
        RETURNING coalesce(f.detail->>'table',f.object_identifier) AS name
    ) SELECT name FROM retired UNION SELECT name FROM drafts ORDER BY name`

// Clearing an unlinked draft and leaving a next step are a single transaction.
// If the producer stops here no further change-feed event may arrive.
func discardUnlinkedDrafts(ctx context.Context, conn *pgxpool.Conn, database string,
	ch VersionChange) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, Tag+clearUnlinked, PostUpgradeCategory, ch.New)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(names) == 0 {
			return err
		}
		return preserveChecks(ctx, tx, database, ch, names)
	})
	if err != nil {
		return fmt.Errorf("post-upgrade plan: discard unlinked drafts: %w", err)
	}
	return nil
}

// The lock and plan identity use the new version, even for reordered events.
const sameDestination = `substring(f.detail->>'change'
    FROM '^version:major:[0-9]+->([0-9]+)@')=$2::int::text`
