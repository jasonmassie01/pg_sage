package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

type approvedProposalKey struct{}

func isRecoveryOrReplace(a store.QueuedAction) bool {
	_, restore := restoreQueueActionID(a)
	return restore || IsRevertCard(a) || IsIndexReplaceSQL(a.ProposedSQL)
}

// Bind the immutable queued revision through the final claim. Re-evaluating
// the same SQL against a new revision must not reuse a previous decision.
func verifyApprovedRevision(ctx context.Context, c *recommendation.Candidate) error {
	a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	if !ok || a.RecommendationID == nil {
		return nil
	}
	if c == nil || c.ID != *a.RecommendationID || a.RecommendationRevision == nil ||
		c.Revision != *a.RecommendationRevision || c.ContentHash != a.ContentHash ||
		!recommendation.SameApprovedSQL(c.Current.ForwardSQL, c.Current.InverseSQL,
			a.ProposedSQL, a.RollbackSQL) {
		return recommendation.ErrRevised
	}
	return nil
}

func (e *Executor) pinConfiguration(ctx context.Context, sql string,
	meta *store.ActionProposalMetadata) error {
	if e.pool == nil {
		return nil
	}
	config, err := e.prepareConfigChange(ctx, sql)
	if err != nil {
		return fmt.Errorf("capture proposed configuration: %w", err)
	}
	if config == nil {
		target, err := readEffectTarget(ctx, e.pool, sql)
		if err != nil {
			return err
		}
		meta.PreconditionHash = target.digest()
		return nil
	}
	hash, err := e.configurationHash(ctx, config)
	if err != nil {
		return err
	}
	meta.PreconditionHash = hash
	return nil
}

func (e *Executor) configurationHash(ctx context.Context, c *configChange) (string, error) {
	id, err := configIdentity(ctx, e.pool, c.sql)
	if err != nil {
		return "", err
	}
	// Exclude volatile performance measurements. Include reset/default
	// markers, source and the server's exact inverse, including TOAST values.
	snapshot := *c
	snapshot.outcome = nil
	state := map[string]any{"target": id, "sql": c.sql}
	snapshot.record(state)
	raw, err := json.Marshal(state)
	if err != nil {
		return "", fmt.Errorf("encode configuration precondition: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func (e *Executor) checkApprovedState(ctx context.Context, c *configChange) error {
	a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	if !ok || a.PreconditionHash == "" {
		return nil
	}
	if c == nil {
		if pilotStep(a) || IsValidationProposal(a) || typedTargetSQL(a.ProposedSQL) {
			return nil
		}
		return errTargetChanged
	}
	hash, err := e.configurationHash(ctx, c)
	if err != nil {
		return err
	}
	if hash != a.PreconditionHash {
		return errTargetChanged
	}
	return nil
}

// ErrApprovalNotCurrent: a queue item's decision no longer authorizes the
// run (it is not approved, another operator decided it, or it expired).
// The operator reviews the current proposal; nothing ran.
var ErrApprovalNotCurrent = errors.New("the approval is no longer current")

// ErrEarlierAttemptUnresolved: an earlier execution attempt for the same
// finding is unresolved, so this run was refused before it started. It
// still wraps ErrIndeterminate (the finding's state is unknown), but the
// refused queue item itself never ran.
var ErrEarlierAttemptUnresolved = errors.New(
	"an earlier execution attempt for this finding is unresolved")

// earlierAttemptRefusal marks checkAttempt's refusal as another attempt's.
func earlierAttemptRefusal(err error) error {
	if errors.Is(err, ErrIndeterminate) {
		return fmt.Errorf("%w: %w", ErrEarlierAttemptUnresolved, err)
	}
	return err
}

// RunUncertainty is the queue status a failed run leaves its item in: ""
// when this run certainly changed nothing (including a refusal because an
// earlier attempt is unresolved), otherwise AmbiguousStatus.
func RunUncertainty(err error) string {
	if errors.Is(err, ErrEarlierAttemptUnresolved) {
		return ""
	}
	return AmbiguousStatus(err)
}

// decisionCurrent is why queue item a no longer authorizes actor's run.
func decisionCurrent(a store.QueuedAction, actor *int, now time.Time) error {
	switch {
	case a.Status != "approved":
		return fmt.Errorf("%w: queue item %d is %s, not approved", ErrApprovalNotCurrent,
			a.ID, a.Status)
	case actor == nil || a.DecidedBy == nil || *a.DecidedBy != *actor:
		return fmt.Errorf("%w: queue item %d was not approved by this operator",
			ErrApprovalNotCurrent, a.ID)
	case !a.ExpiresAt.After(now):
		return fmt.Errorf("%w: queue item %d expired at %s; review the current proposal",
			ErrApprovalNotCurrent, a.ID, a.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// A queue request is a reference to a persisted decision. Under the target
// lease recheck the complete row, including actor, expiry and operating limits.
func (e *Executor) verifyQueuedDecision(ctx context.Context, actor *int) error {
	a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	if !ok {
		return nil
	}
	if err := decisionCurrent(a, actor, time.Now()); err != nil {
		return err
	}
	current, err := store.NewActionStore(e.pool).GetByID(ctx, a.ID)
	if err != nil {
		return err
	}
	if current.Status == "executed" && a.ProposalRef().Kind == "recovery" {
		return fmt.Errorf("action %d is no longer withheld", a.ProposalRef().ID)
	}
	if current.Status != "approved" || current.DecidedBy == nil || *current.DecidedBy != *actor ||
		current.ProposalRef() != a.ProposalRef() {
		return recommendation.ErrRevised
	}
	return nil
}

// Commit a successful queue result with its action ID. An interrupted HTTP
// response cannot leave an executed recommendation looking runnable.
func settleQueuedDecision(ctx context.Context, tx pgx.Tx, action int64) error {
	a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	if !ok {
		return nil
	}
	verification := "pending"
	if IsDropRestoreCard(a) || IsRevertCard(a) || IsValidationProposal(a) {
		// An inverse or an in-transaction catalog check has already succeeded.
		verification = "verified"
	} else if a.RollbackSQL != "" {
		verification = "monitoring"
	}
	tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.action_queue
        SET status='executed',holds_change_slot=false,action_log_id=$2,verification_status=$3,
            last_attempt_at=now(),cooldown_until=NULL
        WHERE id=$1 AND status='approved' AND decided_by=$4 AND finding_id=$5
          AND proposed_sql=$6 AND COALESCE(rollback_sql,'')=$7
          AND COALESCE(content_hash,'')=$8 AND precondition_hash=$9 AND worker=$10`,
		a.ID, action, verification, a.DecidedBy, a.FindingID, a.ProposedSQL, a.RollbackSQL,
		a.ContentHash, a.PreconditionHash, store.ChangeOwner(ctx))
	if err != nil {
		return fmt.Errorf("record approval %d result: %w", a.ID, err)
	}
	if tag.RowsAffected() != 1 {
		return recommendation.ErrRevised
	}
	return nil
}
