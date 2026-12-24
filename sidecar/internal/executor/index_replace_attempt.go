package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// A crash between build and drop is resumable only with the recorded
// build OID. Another session may already have reused the approved name.
func (e *Executor) confirmReplaceBuild(ctx context.Context, r indexReplaceRecord) error {
	oid, err := e.validNewIndex(ctx, r.Plan)
	if err != nil {
		return err
	}
	if oid == 0 || r.NewOID == 0 || oid != r.NewOID {
		return fmt.Errorf("%w: expected replacement OID %d, found %d",
			ErrReplaceIdentityChanged, r.NewOID, oid)
	}
	return nil
}

// Resume the exact attempt without claiming another recommendation or
// assuming that a pending replacement is itself an operator approval.
func (e *Executor) resumeReplaceAttempt(ctx context.Context, r *indexReplaceRecord) (
	context.Context, *recommendation.Claim, error) {
	var id int64
	var raw []byte
	var c recommendation.Claim
	var op, inverse string
	err := e.pool.QueryRow(ctx, `SELECT a.id,COALESCE(a.recommendation_id,0),COALESCE(a.revision,0),
   a.content_hash,COALESCE(a.claim_number,0),a.pre_state,a.operation,a.inverse
   FROM sage.index_replace i JOIN sage.execution_attempt a
   ON a.id=(i.before_state->>'execution_attempt_id')::bigint
   WHERE i.id=$1 AND a.finding_id=i.finding_id AND a.state='indeterminate'
    AND (a.recommendation_id IS NULL OR EXISTS (
     SELECT FROM sage.recommendation p WHERE p.id=a.recommendation_id
      AND p.revision=a.revision AND p.approved_hash=a.content_hash
      AND p.attempt_count=a.claim_number AND p.state='applying'))`, r.ID).
		Scan(&id, &c.ID, &c.Revision, &c.ContentHash, &c.Attempt, &raw, &op, &inverse)
	if errors.Is(err, pgx.ErrNoRows) {
		return ctx, nil, ErrIndeterminate
	}
	if err != nil {
		return ctx, nil, err
	}
	if op != r.pairSQL() || inverse != r.rollbackSQL() {
		return ctx, nil, ErrReplaceIdentityChanged
	}
	var state struct {
		Proposal *store.ProposalRef `json:"proposal"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return ctx, nil, err
	}
	if state.Proposal != nil {
		a, err := store.NewActionStore(e.pool).GetByID(ctx, state.Proposal.QueueID)
		if err != nil {
			return ctx, nil, err
		}
		if a.ProposalRef() != *state.Proposal {
			return ctx, nil, recommendation.ErrRevised
		}
		ctx = context.WithValue(ctx, approvedProposalKey{}, *a)
		if err := e.verifyQueuedDecision(ctx, r.ApprovedBy); err != nil {
			return ctx, nil, err
		}
	}
	r.Before[attemptKey] = id
	if c.ID == 0 {
		return ctx, nil, nil
	}
	return ctx, &c, nil
}
