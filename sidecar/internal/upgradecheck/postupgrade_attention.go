package upgradecheck

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A catalog may have thousands of excluded objects. Keep the count and
// representative names in the handoff without turning any name into a command.
func reviewNames(names []string) string {
	if len(names) == 0 {
		return ""
	}
	const examples = 3
	parts := make([]string, 0, examples+1)
	for _, name := range names[:min(len(names), examples)] {
		parts = append(parts, strconv.Quote(name))
	}
	if len(names) > examples {
		parts = append(parts, fmt.Sprintf("and %d more", len(names)-examples))
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

const manualUpgradeCategory = "post_upgrade_review"

func reviewIdentifier(ch VersionChange) string {
	return fmt.Sprintf("manual upgrade review %d", ch.New)
}

// Use the plan's database/version identity even if event delivery is reordered.
// Serialize under the producer's per-version lock. A replay never reopens a
// person's prior decision. When a proposal is pending, preserve the earlier
// advice until its replacement can cite a plan saved by the independent store.
const manualReviewSQL = `/* pg_sage upgrade_review */
INSERT INTO sage.findings AS f(category, severity, object_type, object_identifier, title,
    detail, recommendation, recommended_sql, rollback_sql, status, last_seen, occurrence_count)
SELECT $1, 'warning', 'database', $2, $3, $4, $5, '', '', 'open', now(), 1
WHERE NOT EXISTS (SELECT FROM sage.findings
    WHERE category=$1 AND object_identifier=$2 AND status<>'open')
ON CONFLICT (category, object_identifier) WHERE status='open' DO UPDATE
    SET title=CASE WHEN EXCLUDED.detail ? 'pending_review' THEN f.title ELSE EXCLUDED.title END,
        recommendation=CASE WHEN EXCLUDED.detail ? 'pending_review' THEN f.recommendation
            ELSE EXCLUDED.recommendation END,
        detail=CASE WHEN EXCLUDED.detail ? 'pending_review'
            THEN (f.detail - 'awaiting_proposal') ||
                jsonb_build_object('pending_review',EXCLUDED.detail->'pending_review')
            ELSE EXCLUDED.detail END,
        last_seen=now()
WHERE (f.detail - 'change') IS DISTINCT FROM (EXCLUDED.detail - 'change')`

func recordUpgradeReview(ctx context.Context, conn *pgxpool.Conn, in postUpgradeInput,
	d postUpgradeDraft) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	id := reviewIdentifier(in.Change)
	total := len(d.Skipped) + len(d.Operator)
	if total == 0 {
		if len(d.Plan.Steps) == 0 {
			return nil
		}
		// Only a durable proposal can supersede the earlier manual handoff.
		_, err := conn.Exec(ctx, Tag+`UPDATE sage.findings SET
            detail=(detail - 'pending_review') || '{"awaiting_proposal":true}'::jsonb
            WHERE category=$1 AND object_identifier=$2 AND status='open'
            AND detail->>'operator_only'='true'`,
			manualUpgradeCategory, id)
		if err != nil {
			return fmt.Errorf("mark upgrade review for proposal: %w", err)
		}
		return nil
	}
	reasons := append([]string{}, d.Skipped...)
	reasons = append(reasons, d.Operator...)
	lines := reasons[:min(3, total)]
	advice := strings.Join(lines, " ")
	if total > len(lines) {
		advice += fmt.Sprintf(" Check the review details for %d more items.", total-len(lines))
	}
	detail := map[string]any{"operator_only": true, "change": in.Change.EventID,
		"database": in.Database, "database_id": in.DatabaseID, "work": reasons,
		"planned_steps": len(d.Plan.Steps)}
	title := fmt.Sprintf("Review remaining maintenance after upgrading to PostgreSQL %d",
		in.Change.NewMajor())
	if in.MismatchedMajor != 0 {
		title = "Confirm the current PostgreSQL version before planning maintenance"
	}
	advice = "At discovery, these checks needed an operator. " + advice
	if len(d.Plan.Steps) != 0 {
		// A first notice must also be truthful if the plan store is down.
		detail["pending_review"] = map[string]any{
			"title": title, "recommendation": advice, "detail": maps.Clone(detail)}
		detail["planned_steps"] = 0
	}
	_, err := conn.Exec(ctx, manualReviewSQL, manualUpgradeCategory, id, title, detail, advice)
	if err != nil {
		return fmt.Errorf("record manual upgrade review: %w", err)
	}
	return nil
}

// Called on creation and rediscovery so interruption after the plan commit
// cannot strand obsolete guidance. No action or performance gain is inferred.
func settleUpgradeReview(ctx context.Context, conn *pgxpool.Conn, database string,
	ch VersionChange, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var publish bool
		if id != 0 {
			const current = `SELECT status='proposed'
                AND current_setting('server_version_num')::int/10000=$3
                FROM sage.plan WHERE id=$1 AND origin='generator' AND origin_ref=$2 FOR UPDATE`
			if err := tx.QueryRow(ctx, Tag+current, id, originRef(database, ch.New),
				ch.NewMajor()).Scan(&publish); err != nil {
				return fmt.Errorf("check proposal status: %w", err)
			}
		}
		sql := retainUpgradeWork
		if publish {
			sql = publishUpgradeWork
		}
		_, err := tx.Exec(ctx, Tag+sql, manualUpgradeCategory, reviewIdentifier(ch), id,
			PostUpgradeCategory)
		return err
	})
	if err != nil {
		return fmt.Errorf("settle manual upgrade review for plan %d: %w", id, err)
	}
	return nil
}

const publishUpgradeWork = `WITH citations AS (
        UPDATE sage.findings f SET status='open', recommended_sql=s.proposed_sql
        FROM sage.plan_step s WHERE s.plan_id=$3 AND f.id=s.finding_id
          AND f.status='pending_proposal' AND f.category=$4 AND f.recommended_sql=''
          AND f.action_log_id IS NULL
    ) UPDATE sage.findings SET
        status=CASE WHEN detail ? 'pending_review' THEN 'open' ELSE 'resolved' END,
        resolved_at=CASE WHEN detail ? 'pending_review' THEN NULL ELSE now() END,
        title=coalesce(detail#>>'{pending_review,title}',title),
        recommendation=coalesce(detail#>>'{pending_review,recommendation}',recommendation),
        detail=CASE WHEN detail ? 'pending_review'
            THEN detail#>'{pending_review,detail}'
            ELSE (detail - 'awaiting_proposal') ||
                jsonb_build_object('resolved_reason','superseded_by_proposal')
            END || jsonb_build_object('proposal_id',$3::bigint)
        WHERE category=$1 AND object_identifier=$2 AND status='open'
          AND detail->>'operator_only'='true' AND recommended_sql=''
          AND (detail->>'awaiting_proposal'='true'
             OR detail#>>'{pending_review,detail,operator_only}'='true')
          AND action_log_id IS NULL`

// A rejected or obsolete plan has no new SQL to offer. If storage never
// finished, the earlier exclusions and any newly discovered manual work
// must both survive. Preserve their display order and drop exact repeats.
const retainUpgradeWork = `WITH retired AS (
        UPDATE sage.findings f SET status='resolved', resolved_at=now(),
            detail=detail || '{"resolved_reason":"proposal_inactive"}'::jsonb
        FROM sage.plan_step s WHERE s.plan_id=$3 AND f.id=s.finding_id
          AND f.status='pending_proposal' AND f.category=$4 AND f.recommended_sql=''
          AND f.action_log_id IS NULL
    ) UPDATE sage.findings f SET
        detail=(detail - 'pending_review' - 'awaiting_proposal' - 'proposal_id') ||
            jsonb_build_object('planned_steps',0,'work',coalesce((
                SELECT jsonb_agg(item ORDER BY first_seen) FROM (
                    SELECT item,min(pos) AS first_seen FROM jsonb_array_elements(
                        coalesce(f.detail->'work','[]'::jsonb) ||
                        coalesce(f.detail#>'{pending_review,detail,work}','[]'::jsonb)
                    ) WITH ORDINALITY AS items(item,pos) GROUP BY item
                ) work), '[]'::jsonb))
        WHERE category=$1 AND object_identifier=$2 AND status='open'
          AND detail->>'operator_only'='true' AND recommended_sql=''
          AND (detail ? 'pending_review' OR detail->>'awaiting_proposal'='true')
          AND action_log_id IS NULL`
