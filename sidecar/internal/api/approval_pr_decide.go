package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/pg-sage/sidecar/internal/gitops"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// Approve implements gitops.ApprovalQueue with approveAndRunExpecting: the
// same readiness gate, single-use SQL-matched approval, executor run and
// outcome record as an approval in the app.
func (q *ApprovalPRQueue) Approve(ctx context.Context, database string, queueID,
	userID int, expectSQL string) (string, error) {
	inst := q.instance(database)
	if inst == nil {
		return "", fmt.Errorf("database %s is not monitored", database)
	}
	if userID <= 0 || expectSQL == "" {
		return "", fmt.Errorf("approving %s/%d by PR: a user and the card's SQL are "+
			"required", database, queueID)
	}
	as := store.NewActionStore(inst.Pool)
	if err := stillPending(ctx, as, queueID); err != nil {
		return "", err
	}
	body, refused := approveAndRunExpecting(ctx, as, inst.Executor, queueID, userID,
		expectSQL)
	if refused != nil {
		if refused.approveErr != nil {
			if err := stillPending(ctx, as, queueID); err != nil {
				return "", err
			}
			return "", fmt.Errorf("the approval was refused: %w", refused.approveErr)
		}
		return "", errors.New(refused.msg)
	}
	return approvalOutcomeText(database, body), nil
}

// stillPending is ErrAlreadyDecided once the item left pending.
func stillPending(ctx context.Context, as *store.ActionStore, queueID int) error {
	a, err := as.GetByID(ctx, queueID)
	if err != nil {
		return fmt.Errorf("reading queue item %d: %w", queueID, err)
	}
	if a.Status != "pending" {
		return fmt.Errorf("%w (%s)", gitops.ErrAlreadyDecided, a.Status)
	}
	return nil
}

// The fast path also returns approved, with executed set to true.
func approvalInProgress(body map[string]any) bool {
	return body["status"] == "executing" ||
		body["status"] == "approved" && body["ok"] == true && body["executed"] != true
}

// A detached approval can outlive a PR poll or chat callback. The queue ID
// identifies the change only in the database where it was approved.
func approvalProgressText(database string, body map[string]any) string {
	if !approvalInProgress(body) {
		return ""
	}
	state := "is awaiting execution"
	if body["status"] == "executing" {
		state = "started"
	}
	number := ""
	if id, ok := body["queue_id"].(int); ok && id > 0 {
		number = fmt.Sprintf(" #%d", id)
	}
	return fmt.Sprintf("Change%s on %s %s. Check Changes for the result.", number, database, state)
}

// approvalOutcomeText is what an approval did, for the PR comment.
func approvalOutcomeText(database string, body map[string]any) string {
	if progress := approvalProgressText(database, body); progress != "" {
		return progress
	}
	switch unresolved := unresolvedOutcomeText(body); {
	case body["status"] == "scheduled":
		return fmt.Sprintf("scheduled for the maintenance window opening %v",
			body["run_after_label"])
	case unresolved != "":
		return "approved, but " + unresolved
	case body["executed"] != true:
		return fmt.Sprintf("approved, but the change did not run: %v", body["error"])
	}
	return fmt.Sprintf("ran on %s (verification: %v)", database, body["verification_status"])
}

// Reject honors the snapshot from before the poll. A direct caller without
// one still binds its first read to the transaction, like the reason-only API.
func (q *ApprovalPRQueue) Reject(ctx context.Context, database string, queueID,
	userID int, reason string) error {
	item, ok := gitops.ReviewedRejection(ctx)
	if !ok {
		var err error
		item, err = q.Item(ctx, database, queueID)
		if err != nil {
			return err
		}
	}
	if item.Card.Database != database || item.Card.QueueID != queueID {
		return gitops.ErrItemChanged
	}
	if item.Card.Status != "pending" {
		return gitops.ErrAlreadyDecided
	}
	inst := q.instance(database)
	if inst == nil {
		return gitops.ErrItemChanged
	}
	reg := cardRegistration{inst: inst, key: item.RegistrationKey}
	err := reg.reject(ctx, q.Mgr, item.Card, userID, reason)
	switch {
	case errors.Is(err, store.ErrNotPending):
		return gitops.ErrAlreadyDecided
	case errors.Is(err, recommendation.ErrRevised):
		return gitops.ErrItemChanged
	default:
		return err
	}
}
