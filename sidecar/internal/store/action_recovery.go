package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// An older drop kept pg_get_indexdef(), sometimes followed by a semicolon.
// Its restore card inserts CONCURRENTLY at the DDL prefix. Compare only
// that spelling in addition to the exact operation. Preserve every byte
// of the target, quoted identifiers, predicates and literals. The executor
// also validates the parsed drop and restore before effects.
const recoveryOperationSQL = `(
 a.rollback_sql COLLATE "C" = q.proposed_sql OR (
  a.action_type='drop_index'
  AND (q.action_type='restore_dropped_index' OR
       (q.action_type='revert_action' AND a.outcome='verification_expired'))
  AND q.proposed_sql COLLATE "C" ~ '^CREATE (UNIQUE )?INDEX CONCURRENTLY '
  AND q.proposed_sql COLLATE "C" = regexp_replace(
    regexp_replace(a.rollback_sql COLLATE "C", ';$', ''),
    '^(CREATE (UNIQUE )?INDEX )(?!CONCURRENTLY )', E'\\1CONCURRENTLY ')))`

// Use the same recorded action and inverse for listing, readiness, the
// approval or schedule and the final compare-and-set under a queue lock.
const recoveryEvidenceSQL = `(
 q.action_type IN ('restore_dropped_index','revert_action')
 AND q.recommendation_id IS NULL AND COALESCE(a.finding_id,0)=q.finding_id
 AND a.database_id IS NOT DISTINCT FROM q.database_id
 AND q.identity_key=q.action_type||':action:'||a.id AND q.proposed_sql<>''
 AND ` + recoveryOperationSQL + `
 AND CASE WHEN q.action_type='revert_action' THEN
   a.id=q.reverts_action_id AND a.outcome IN ('rollback_skipped','verification_expired')
 ELSE a.outcome='rollback_withheld' AND a.action_type='drop_index'
   AND (q.reverts_action_id IS NULL OR q.reverts_action_id=a.id)
 END)`

// RecoveryCurrent checks a card fetched by ID as strictly as the pending list.
func (s *ActionStore) RecoveryCurrent(ctx context.Context, card QueuedAction) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ref := card.ProposalRef()
	row, err := scanQueuedAction(s.pool.QueryRow(ctx, queuedActionSelectSQL+`
 WHERE q.id=$1 AND EXISTS(SELECT FROM sage.action_log a
  WHERE a.id=$2 AND `+recoveryEvidenceSQL+`)`, card.ID, ref.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read recovery card %d: %w", card.ID, err)
	}
	return row.Status == card.Status && row.ProposalRef() == ref, nil
}

// ClaimApprovedRecovery must observe an approved, unexpired card and a
// still-withheld source at the same instant. The caller separately locks
// the exact operation and the prior state before executing the effect.
func (s *ActionStore) ClaimApprovedRecovery(ctx context.Context, card QueuedAction,
	source int64) (bool, error) {
	if !validRecoveryClaim(card, source) {
		return false, nil
	}
	var claimed bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		claimed, err = ClaimApprovedRecoveryTx(ctx, tx, card, source)
		return err
	})
	return claimed && err == nil, err
}

func validRecoveryClaim(card QueuedAction, source int64) bool {
	ref := card.ProposalRef()
	return source > 0 && ref.Kind == "recovery" && ref.ID == source &&
		card.Status == "approved" && card.DecidedBy != nil && *card.DecidedBy > 0
}

// ClaimApprovedRecoveryTx allows a replacement to commit its first undo
// step in the transaction that claims the exact approved card and source.
func ClaimApprovedRecoveryTx(ctx context.Context, tx pgx.Tx, card QueuedAction,
	source int64) (bool, error) {
	if tx == nil || !validRecoveryClaim(card, source) {
		return false, nil
	}

	current, err := scanQueuedAction(tx.QueryRow(ctx, queuedActionSelectSQL+`
 WHERE q.id=$1 AND q.status='approved' AND q.decided_by=$2 FOR UPDATE`,
		card.ID, *card.DecidedBy))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || current.ProposalRef() != card.ProposalRef() {
		return false, err
	}
	tag, err := tx.Exec(ctx, `/* pg_sage */
 UPDATE sage.action_log a SET outcome='rolling_back',measured_at=now()
 FROM sage.action_queue q
 WHERE q.id=$1 AND a.id=$2 AND q.expires_at>clock_timestamp() AND `+recoveryEvidenceSQL,
		card.ID, source)
	return tag.RowsAffected() == 1 && err == nil, err
}
