package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Each step belongs to this database, this relation and this incarnation.
// Looking up the captured OID avoids a full catalog walk and does not acquire
// locks on application tables. Names are compared with server-quoted names.
const currentStep = `EXISTS (
    SELECT FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
    JOIN pg_catalog.pg_database d ON d.datname=current_database()
    WHERE c.oid=coalesce(f.detail->>'analyze_relid',
                         f.detail#>>'{upgrade_index,relation_oid}')::oid
    AND f.category='post_upgrade' AND c.relpersistence<>'t' AND (
        (f.object_type='table' AND c.relkind IN ('r','p','m')
         AND f.detail->>'analyze_dbid'=d.oid::text
         AND f.detail->>'analyze_node'=c.relfilenode::text
         AND coalesce(f.detail->>'analyze_parent','false')=(c.relkind='p')::text
         AND f.detail->>'table'=pg_catalog.format('%I.%I',n.nspname,c.relname)
         AND s.proposed_sql=CASE WHEN c.relkind='p'
             AND current_setting('server_version_num')::int>=180000
             THEN 'ANALYZE ONLY ' ELSE 'ANALYZE ' END || (f.detail->>'table'))
        OR (f.object_type='index' AND c.relkind='i'
         AND f.detail#>>'{upgrade_index,database_oid}'=d.oid::text
         AND f.detail#>>'{upgrade_index,relation_oid}'=c.oid::text
         AND f.detail#>>'{upgrade_index,relfilenode}'=c.relfilenode::text
         AND s.proposed_sql='REINDEX INDEX CONCURRENTLY ' ||
             pg_catalog.format('%I.%I',n.nspname,c.relname))
    ))`

func receiptState(ctx context.Context, tx pgx.Tx, database string, ch VersionChange,
	id int64) (publish, owned bool, err error) {
	if id == 0 {
		return false, false, nil
	}
	const lock = `SELECT status, current_setting('server_version_num')::int/10000=$3
            AND pause_reason=''
        FROM sage.plan WHERE id=$1 AND origin='generator' AND origin_ref=$2 FOR UPDATE`
	var status changeplan.Status
	var matching bool
	err = tx.QueryRow(ctx, Tag+lock, id, originRef(database, ch.New), ch.NewMajor()).
		Scan(&status, &matching)
	if err != nil {
		return false, false, fmt.Errorf("check proposal status: %w", err)
	}
	switch status {
	case changeplan.StatusApproved, changeplan.StatusRunning, changeplan.StatusHalted:
		return false, true, nil // A live owner decision belongs to the plan engine.
	case changeplan.StatusProposed:
		if matching {
			const valid = `SELECT count(*)>0 AND bool_and(` + currentStep + `)
                FROM sage.plan_step s LEFT JOIN sage.findings f ON f.id=s.finding_id
                WHERE s.plan_id=$1`
			err = tx.QueryRow(ctx, Tag+valid, id).Scan(&publish)
			if err != nil {
				return false, false, fmt.Errorf("check proposed upgrade targets: %w", err)
			}
		}
		if !publish {
			err = changeplan.WithdrawStaleUpgrade(ctx, tx, id, ch.New)
			if err != nil {
				return false, false, fmt.Errorf("withdraw changed upgrade proposal: %w", err)
			}
		}
	}
	return publish, false, nil
}

const withdrawSteps = `WITH inactive AS (
    UPDATE sage.findings f SET status='resolved', resolved_at=now(),
    recommended_sql='', detail=detail || '{"resolved_reason":"proposal_inactive"}'::jsonb
    FROM sage.plan_step s WHERE s.plan_id=$1 AND f.id=s.finding_id AND f.category=$2
      AND ((f.status='pending_proposal' AND f.recommended_sql='')
        OR (f.status='open' AND f.recommended_sql=s.proposed_sql))
      AND f.acted_on_at IS NULL AND f.action_log_id IS NULL
      AND NOT EXISTS (SELECT FROM sage.action_queue q WHERE q.finding_id=f.id)
      AND NOT EXISTS (SELECT FROM sage.action_log a WHERE a.finding_id=f.id)
    RETURNING coalesce(f.detail->>'table',f.object_identifier) AS name
    ) SELECT DISTINCT name FROM inactive WHERE EXISTS (
        SELECT FROM sage.plan WHERE id=$1 AND status='proposed' AND pause_reason<>''
    ) OR EXISTS (
        SELECT FROM sage.plan_event WHERE plan_id=$1 AND kind='voided'
          AND detail->>'reason'='upgrade_target_changed'
    ) ORDER BY name`

const unsettledReview = `(detail ? 'pending_review' OR detail->>'awaiting_proposal'='true'
    OR detail->>'planned_steps' ~ '^[1-9][0-9]*$')`

func retainUpgradeWork(ctx context.Context, tx pgx.Tx, database string,
	ch VersionChange, id int64) error {
	rows, err := tx.Query(ctx, Tag+withdrawSteps, id, PostUpgradeCategory)
	if err != nil {
		return fmt.Errorf("withdraw obsolete upgrade advice: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read unchecked upgrade targets: %w", err)
	}
	return preserveChecks(ctx, tx, database, ch, names)
}

func preserveChecks(ctx context.Context, tx pgx.Tx, database string,
	ch VersionChange, names []string) error {
	var missed []string
	for _, name := range names {
		missed = append(missed, "Review the unfinished maintenance for "+strconv.Quote(name)+".")
	}
	const read = `SELECT id,detail->'work',detail#>'{pending_review,detail,work}'
        FROM sage.findings WHERE category=$1 AND object_identifier=$2 AND status='open'
          AND detail->>'operator_only'='true' AND recommended_sql=''
          AND action_log_id IS NULL AND acted_on_at IS NULL AND ($3 OR ` + unsettledReview + `)
        FOR UPDATE`
	var finding int64
	var old, pending []string
	key := reviewIdentifier(ch)
	err := tx.QueryRow(ctx, Tag+read, manualUpgradeCategory, key, len(missed) > 0).
		Scan(&finding, &old, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		if len(missed) == 0 {
			return nil
		}
		detail := map[string]any{"operator_only": true, "change": ch.EventID,
			"database": database, "planned_steps": 0, "work": missed}
		_, err = tx.Exec(ctx, manualReviewInsert+" ON CONFLICT DO NOTHING",
			manualUpgradeCategory, key, "Review unfinished upgrade maintenance", detail,
			reviewAdvice(missed))
		return err
	}
	if err != nil {
		return fmt.Errorf("read earlier manual upgrade review: %w", err)
	}
	work := remainingChecks(old, append(pending, missed...))
	const write = `UPDATE sage.findings SET recommendation=$2,
        detail=(detail - 'pending_review' - 'awaiting_proposal' - 'proposal_id') ||
            jsonb_build_object('planned_steps',0,'work',$3::text[])
        WHERE id=$1`
	_, err = tx.Exec(ctx, Tag+write, finding, reviewAdvice(work), work)
	return err
}

// A legacy interruption could leave an instruction to run SQL after a
// proposal that never existed. Preserve the object as a manual check.
func remainingChecks(old, pending []string) []string {
	const prefix = "REINDEX INDEX CONCURRENTLY "
	const suffix = ": past the plan's 50 steps; run it after the plan"
	seen := make(map[string]bool)
	work := make([]string, 0, len(old)+len(pending))
	for _, item := range append(old[:len(old):len(old)], pending...) {
		if strings.HasPrefix(item, prefix) && strings.HasSuffix(item, suffix) {
			name := strings.TrimSuffix(strings.TrimPrefix(item, prefix), suffix)
			item = "Review " + strconv.Quote(name) + " separately before any maintenance."
		}
		if !seen[item] && item != "" {
			seen[item] = true
			work = append(work, item)
		}
	}
	return work
}

func reviewAdvice(work []string) string {
	if len(work) == 0 {
		return "Review the upgrade before scheduling maintenance."
	}
	lines := work[:min(3, len(work))]
	advice := "At discovery, these checks needed an operator. " + strings.Join(lines, " ")
	if extra := len(work) - len(lines); extra > 0 {
		advice += fmt.Sprintf(" Check the review details for %d more items.", extra)
	}
	return advice
}

// A historical owner decision can remain on the queue after an interruption.
// Keep its evidence intact and name the outstanding review before creating a plan.
func (d *postUpgradeDraft) checkExistingWork(ctx context.Context, conn *pgxpool.Conn) error {
	if len(d.Findings) == 0 {
		return nil
	}
	keys := make([]string, len(d.Findings))
	for i, f := range d.Findings {
		keys[i] = f.Ident
	}
	const checked = `SELECT object_identifier FROM sage.findings WHERE category=$1
        AND object_identifier=ANY($2::text[]) AND (status='open' OR
            (status='suppressed' AND (suppressed_until IS NULL OR suppressed_until>now())))
        ORDER BY id LIMIT 1`
	var conflict string
	err := conn.QueryRow(ctx, Tag+checked, PostUpgradeCategory, keys).Scan(&conflict)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check outstanding upgrade work: %w", err)
	}
	d.Operator = append([]string{"Review the existing finding for " + strconv.Quote(conflict) +
		" before planning more maintenance."}, d.Operator...)
	for i, finding := range d.Findings {
		if finding.Ident != conflict {
			name := d.Plan.Scope.Objects[i]
			d.Operator = append(d.Operator, "Review the unfinished maintenance for "+
				strconv.Quote(name)+".")
		}
	}
	d.Findings, d.Plan.Steps = nil, nil
	return nil
}
