package recommendation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/backendguard"
)

// legacyFindingSQL selects the columns legacyProposal maps, from the
// findings row aliased f.
const legacyFindingSQL = `f.category, f.object_identifier, COALESCE(f.object_type, ''),
	f.title, f.severity, COALESCE(f.recommendation, ''), f.detail`

// MigrateLegacy maps pre-state-machine data into recommendations for
// database: every open finding with SQL becomes a proposed recommendation,
// and unexecuted pending or approved action_queue rows are linked to
// the revision holding its exact SQL. An approval keeps its approver and
// is pinned to that revision (created, marked migrated, when the content
// differs from the finding's). A CREATE INDEX rollback that drops another
// index is repaired first in open findings and last in unapproved
// revisions (index_inverse.go). A session command cannot inherit an old
// decision from the current finding. Its original observation is unknown.
// Idempotent: linked rows are skipped.
func MigrateLegacy(
	ctx context.Context, pool *pgxpool.Pool, database string,
) (MigrationReport, error) {
	s := NewStore(pool)
	var report MigrationReport
	repaired, err := s.repairFindingInverses(ctx)
	report.InversesRepaired = repaired
	if err != nil {
		return report, err
	}
	created, err := s.migrateFindings(ctx, database)
	report.Findings = created
	if err != nil {
		return report, err
	}
	if err = s.migrateQueue(ctx, database, &report); err != nil {
		return report, err
	}
	repaired, err = s.repairRevisionInverses(ctx, database)
	report.InversesRepaired += repaired
	return report, err
}

func scanLegacyProposal(row pgx.Row, database string, extra ...any) (Proposal, error) {
	p := Proposal{DatabaseName: database}
	var detail []byte
	dest := append(extra, &p.Category, &p.Target, &p.ObjectType, &p.Title, &p.Severity,
		&p.Recommendation, &detail)
	if err := row.Scan(dest...); err != nil {
		return p, err
	}
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &p.Evidence); err != nil {
			return p, fmt.Errorf("decode finding detail: %w", err)
		}
	}
	return p, nil
}

func (s *Store) migrateFindings(ctx context.Context, database string) (int, error) {
	rows, err := s.pool.Query(ctx, `/* pg_sage */ SELECT f.recommended_sql,
		COALESCE(f.rollback_sql, ''), `+legacyFindingSQL+`
		FROM sage.findings f
		WHERE f.status = 'open' AND COALESCE(f.recommended_sql, '') <> ''
		  AND NOT EXISTS (SELECT 1 FROM sage.recommendation r
		                   WHERE r.finding_id = f.id AND r.state IN `+liveStatesSQL+`)
		ORDER BY f.id`)
	if err != nil {
		return 0, fmt.Errorf("list legacy findings: %w", err)
	}
	proposals, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Proposal, error) {
		var forward, inverse string
		p, err := scanLegacyProposal(row, database, &forward, &inverse)
		p.ForwardSQL, p.InverseSQL = forward, inverse
		return p, err
	})
	if err != nil {
		return 0, err
	}
	created := 0
	for _, p := range proposals {
		if _, _, signal := backendguard.ParseSignal(p.ForwardSQL); signal {
			continue // only a fresh analyzer observation can propose a signal
		}
		var res ProposeResult
		err := s.withTx(ctx, func(tx pgx.Tx) error {
			var err error
			res, err = proposeTx(ctx, tx, p, SourceMigrated)
			return err
		})
		if err != nil {
			return created, fmt.Errorf("migrate finding %s/%s: %w", p.Category, p.Target, err)
		}
		if res.Outcome == OutcomeCreated {
			created++
		}
	}
	return created, nil
}

// legacyQueued is one unlinked action_queue row and the proposal it makes.
type legacyQueued struct {
	id        int64
	status    string
	decidedBy *int
	open      bool
	proposal  Proposal
}

func (s *Store) migrateQueue(
	ctx context.Context, database string, report *MigrationReport,
) error {
	rows, err := s.pool.Query(ctx, `/* pg_sage */ SELECT q.id, q.status, q.decided_by,
		f.id IS NOT NULL, q.proposed_sql, COALESCE(q.rollback_sql, ''),
		COALESCE(f.category, ''), COALESCE(f.object_identifier, ''),
		COALESCE(f.object_type, ''), COALESCE(f.title, ''), COALESCE(f.severity, ''),
		COALESCE(f.recommendation, ''), f.detail
		FROM sage.action_queue q
		LEFT JOIN sage.findings f ON f.id = q.finding_id AND f.status = 'open'
		WHERE q.recommendation_id IS NULL AND q.action_log_id IS NULL
		  AND q.status IN ('pending', 'approved')
		ORDER BY q.id`)
	if err != nil {
		return fmt.Errorf("list legacy queued actions: %w", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (legacyQueued, error) {
		var q legacyQueued
		var forward, inverse string
		p, err := scanLegacyProposal(row, database, &q.id, &q.status, &q.decidedBy,
			&q.open, &forward, &inverse)
		p.ForwardSQL, p.InverseSQL = forward, inverse
		q.proposal = p
		return q, err
	})
	if err != nil {
		return err
	}
	for _, q := range queued {
		if err := s.migrateQueued(ctx, q, report); err != nil {
			return fmt.Errorf("migrate queued action %d: %w", q.id, err)
		}
	}
	return nil
}

// migrateQueued links one queue row to the revision of its exact SQL and
// carries its approval over.
func (s *Store) migrateQueued(
	ctx context.Context, q legacyQueued, report *MigrationReport,
) error {
	if !q.open {
		report.Skipped++ // no open finding: it can never be approved or run
		return nil
	}
	if q.proposal.Category == "unused_index" && ActionType(q.proposal.ForwardSQL) == "drop_index" {
		report.Skipped++
		return s.retireUnboundUnusedDrop(ctx, q)
	}
	if _, _, signal := backendguard.ParseSignal(q.proposal.ForwardSQL); signal {
		report.Skipped++
		return s.retireUnboundSignal(ctx, q)
	}
	return s.withTx(ctx, func(tx pgx.Tx) error {
		res, err := proposeTx(ctx, tx, q.proposal, SourceMigrated)
		if err != nil {
			return err
		}
		if q.proposal.Category == "duplicate_index" &&
			(res.Outcome == OutcomeNoFinding || res.Outcome == OutcomeHeld) {
			report.Skipped++
			return nil
		}
		rec := res.Recommendation
		if _, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
			SET recommendation_id = $2, recommendation_revision = $3, content_hash = $4
			WHERE id = $1`, q.id, rec.ID, rec.Revision, rec.ContentHash); err != nil {
			return err
		}
		report.QueueLinked++
		if q.status != "approved" {
			return nil
		}
		actor := "migrated"
		if q.decidedBy != nil {
			actor = "user:" + strconv.Itoa(*q.decidedBy)
		}
		_, err = approveTx(ctx, tx, rec.ID, rec.ContentHash, actor,
			fmt.Sprintf("migrated approval of action_queue %d", q.id))
		if errors.Is(err, ErrConflict) {
			report.Skipped++ // already past approval; nothing to carry over
			return nil
		}
		if err == nil {
			report.ApprovalsMigrated++
		}
		return err
	})
}

// An old unlinked approval contains no observation of its own. Never borrow
// today's OIDs from the open finding. Leave typed, claimed and recovery cards
// with their owners, including cards for a replacement with a DROP step.
func (s *Store) retireUnboundUnusedDrop(ctx context.Context, q legacyQueued) error {
	if !dropIndexPattern.MatchString(q.proposal.ForwardSQL) {
		return nil
	}
	_, err := s.pool.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
		SET status='superseded', reason='Review the latest unused-index observation.'
		WHERE id=$1 AND proposed_sql=$2 AND recommendation_id IS NULL
		  AND action_log_id IS NULL AND reverts_action_id IS NULL AND worker=''
		  AND status IN ('pending','approved') AND COALESCE(content_hash,'')=''
		  AND precondition_hash='' AND COALESCE(action_type,'') IN ('','drop_unused_index')
		  AND (COALESCE(identity_key,'')='' OR starts_with(identity_key,'unused_index:'))`,
		q.id, q.proposal.ForwardSQL)
	return err
}

// An ordinary unbound decision would suppress a fresh proposal for the
// same SQL. Leave other owners' approvals (including Sage SRE) untouched.
func (s *Store) retireUnboundSignal(ctx context.Context, q legacyQueued) error {
	switch q.proposal.Category {
	case "lock_chain", "runaway_query", "connection_leak":
	default:
		return nil
	}
	_, err := s.pool.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
		SET status='superseded', reason='Review the current session before acting'
		WHERE id=$1 AND proposed_sql=$2 AND recommendation_id IS NULL
		  AND action_log_id IS NULL AND status IN ('pending','approved')
		  AND (COALESCE(identity_key,'')='' OR starts_with(identity_key,$3||':'))`,
		q.id, q.proposal.ForwardSQL, q.proposal.Category)
	return err
}
