package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/store"
)

// An operation authorized by a recorded action or a policy decision
// need not have an open finding. The row ID is its durable fence token.
type specialistEffect struct {
	kind        string
	source      int64
	findingID   int
	decision    int64
	key         string
	operation   string
	inverse     string
	before      map[string]any
	replacement *indexReplaceRecord // paired undo, settled in the recovery transaction
}

const insertSpecialistAttempt = `/* pg_sage executor */
 INSERT INTO sage.execution_attempt
   (database_name,effect_kind,source_action_id,decision_id,content_hash,
    idempotency_key,operation,inverse,pre_state,target_key,finding_id)
 VALUES(COALESCE(NULLIF($1,''),current_database()),$2,NULLIF($3::bigint,0),
    NULLIF($4::bigint,0),$5,$6,$7,$8,$9::jsonb,NULLIF($10,''),NULLIF($11::bigint,0))
 RETURNING id`

func (e *Executor) beginEffect(ctx context.Context, effect specialistEffect) (int64, error) {
	if effect.kind == "" || strings.TrimSpace(effect.operation) == "" || effect.before == nil {
		return 0, errors.New("missing effect kind, operation or prior state")
	}
	if q, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); ok {
		effect.before["proposal"] = q.ProposalRef()
	}
	raw, err := json.Marshal(effect.before)
	if err != nil {
		return 0, fmt.Errorf("encode %s prior state: %w", effect.kind, err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(effect.operation+"\x00"+effect.inverse)))
	t, _ := effect.before["effect_target"].(effectTarget)
	if effect.key == "" {
		effect.key = effect.kind + ":" + hash
	}
	var id int64
	err = pgx.BeginTxFunc(ctx, e.controlDB(), readCommitted, func(tx pgx.Tx) error {
		if err := boundApprovalLock(ctx, tx); err != nil {
			return err
		}
		if err := lockQueuedEffect(ctx, tx); err != nil {
			return err
		}
		if effect.kind == "recovery" {
			if err := effect.lockRecovery(ctx, tx); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, insertSpecialistAttempt, e.databaseName, effect.kind, effect.source,
			effect.decision, hash, effect.key, effect.operation, effect.inverse, raw,
			t.key(), effect.findingID).Scan(&id)
	})
	if err != nil {
		if isDuplicateAttempt(err) {
			return 0, fmt.Errorf("%w: reconcile %s before retry",
				ErrIndeterminate, effect.key)
		}
		if id > 0 {
			return 0, fmt.Errorf("%w: inspect %s attempt %d: %w",
				ErrIndeterminate, effect.kind, id, err)
		}
		return 0, fmt.Errorf("persist %s prior to execution: %w", effect.kind, err)
	}
	effect.before[attemptKey] = id
	return id, nil
}

func isDuplicateAttempt(err error) bool {
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == "23505"
}

// Check the same persisted operator reference in the transaction that
// publishes the fence. The complete digest is also checked at admission.
func lockQueuedEffect(ctx context.Context, tx pgx.Tx) error {
	a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	if u, upgrade := ctx.Value(upgradePlanKey{}).(upgradeStep); upgrade {
		if u.claim == nil {
			return errUpgradeApproval
		}
		if err := u.claim(ctx, tx); err != nil {
			return err
		}
		a, ok = u.queue, true
	}
	if !ok {
		return nil
	}
	var id int
	err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT id FROM sage.action_queue
  WHERE id=$1 AND status='approved' AND decided_by=$2 AND expires_at>clock_timestamp()
    AND finding_id=$3 AND proposed_sql=$4 AND COALESCE(rollback_sql,'')=$5
    AND COALESCE(content_hash,'')=$6 AND precondition_hash=$7
    AND recommendation_id IS NOT DISTINCT FROM $8::bigint
    AND recommendation_revision IS NOT DISTINCT FROM $9::int
    AND COALESCE(identity_key,'')=$10 AND reverts_action_id IS NOT DISTINCT FROM $11::bigint
    AND COALESCE(proposed_by,'')=$12 AND COALESCE(principal_id,'')=$13
    AND expires_at=$14 AND COALESCE(proposed_via,'')=$15
    AND COALESCE(policy_decision,'')=$16 AND COALESCE(action_type,'')=$17
    AND action_risk=$18 AND database_id IS NOT DISTINCT FROM $19::int
    AND COALESCE(NULLIF(guardrails,'null'::jsonb),'[]'::jsonb)=
       COALESCE(to_jsonb($20::text[]),'[]'::jsonb)
  FOR SHARE`, a.ID, a.DecidedBy, a.FindingID, a.ProposedSQL, a.RollbackSQL, a.ContentHash,
		a.PreconditionHash, a.RecommendationID, a.RecommendationRevision, a.IdentityKey,
		a.RevertsActionID, a.ProposedBy, a.PrincipalID, a.ExpiresAt, a.ProposedVia,
		a.PolicyDecision, a.ActionType, a.ActionRisk, a.DatabaseID, a.Guardrails).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrBackendApprovalRequired
	}
	return err
}

func (s specialistEffect) lockRecovery(ctx context.Context, tx pgx.Tx) error {
	var id int64
	err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT id FROM sage.action_log
  WHERE id=$1 AND sql_executed=$2 AND rollback_sql=$3 AND outcome=$4
  FOR SHARE`, s.source, s.before["source_sql"], s.before["stored_inverse"],
		s.before["source_outcome"]).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return errTargetChanged
	}
	return err
}
