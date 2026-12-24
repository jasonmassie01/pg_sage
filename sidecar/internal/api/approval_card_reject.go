package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/approvalcard"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

type rejectionRequest struct {
	Answer   string          `json:"answer"`
	Object   string          `json:"object"`
	Until    *time.Time      `json:"-"`
	Reason   string          `json:"reason"`
	CardHash json.RawMessage `json:"card_hash"`
}

// Reject only an unambiguous request. A typo in the fingerprint field, a
// second JSON value or case aliases cannot opt in to reason-only rejection.
func decodeRejection(w http.ResponseWriter, r *http.Request, req *rejectionRequest) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || !unambiguousReview(json.NewDecoder(bytes.NewReader(raw)), 0) ||
		dec.Decode(req) != nil || !errors.Is(dec.Decode(new(struct{})), io.EOF) {
		denyCode(w, "use one reason and the reviewed card_hash", "invalid_request",
			http.StatusBadRequest)
		return false
	}
	return true
}

// A read view chooses the target. The live registry can only refuse a stale one.
type cardRegistration struct {
	inst *fleet.DatabaseInstance
	key  string
}

func bindCardRegistration(inst *fleet.DatabaseInstance) cardRegistration {
	return cardRegistration{inst: inst, key: inst.RegistrationKey()}
}

func (b cardRegistration) current(mgr *fleet.DatabaseManager) bool {
	return b.inst != nil && b.key != "" && mgr != nil &&
		mgr.GetInstance(b.inst.Name) == b.inst && b.inst.RegistrationKey() == b.key
}

// Browser and CLI reviews must survive neither a registration swap nor reuse
// of a local queue number. Keep the opaque 64-hex wire format. The durable
// channel hashes remain content hashes and are never accepted on this route.
func (b cardRegistration) reviewHash(c approvalcard.Card) string {
	content := fmt.Appendf(nil, "approval-review-v1\x00%s\x00%s\x00%d\x00%d\x00%s\x00%s\x00%s",
		b.key, c.Database, c.QueueID, c.ProposedAt.UnixMicro(),
		c.Reference.Digest, c.CardHash, c.Risk.Tier)
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// Keep waits on the queue and signal evidence outside the fleet lifecycle
// reservation. Only commit if this exact publication still owns the name.
func (b cardRegistration) reject(ctx context.Context, mgr *fleet.DatabaseManager,
	card approvalcard.Card, userID int, reason string) error {
	return b.rejectWithAnswer(ctx, mgr, card, userID, &rejectionRequest{Reason: reason})
}

func (b cardRegistration) rejectWithAnswer(ctx context.Context, mgr *fleet.DatabaseManager,
	card approvalcard.Card, userID int, req *rejectionRequest) error {
	if !b.current(mgr) || b.inst.Name != card.Database || b.inst.Pool == nil {
		return recommendation.ErrRevised
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	record := b.inst.Executor != nil && b.inst.Executor.PermissionStore() != nil
	var key store.AnswerTarget
	if record {
		var err error
		key, err = answerTarget(ctx, b.inst, card.QueueID)
		if err != nil {
			return err
		}
		if req.Answer == "" {
			req.Answer = "not_now"
		}
		if req.Answer == "never" && (req.Object != key.Object || !key.CanDeclineTable()) {
			return store.ErrAnswer
		}
	} else if req.Answer != "" {
		return store.ErrAnswer
	}
	tx, err := b.inst.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting rejection for action %d: %w", card.QueueID, err)
	}
	defer rollbackRejection(ctx, tx, card)
	if err := approvalcard.RejectTx(ctx, tx, card, userID, req.Reason); err != nil {
		return err
	}
	if record {
		req.Until, err = store.RecordAnswer(ctx, tx, card.QueueID, userID, key, req.Answer, req.Reason)
		if err != nil {
			return err
		}
	}
	return mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		_, err := op.ValidateReplacement(b.inst.Name, b.inst.Name, b.inst)
		if err != nil || b.inst.RegistrationKey() != b.key {
			return recommendation.ErrRevised
		}
		return tx.Commit(ctx)
	})
}

func rollbackRejection(ctx context.Context, tx pgx.Tx, card approvalcard.Card) {
	cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer done()
	if err := tx.Rollback(cleanup); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		slog.Warn("rejection rollback failed", "queue_id", card.QueueID, "error", err)
	}
}

func rejectionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrAnswer):
		denyCode(w, "Choose a current answer for this target and a note of at most 500 characters.",
			"invalid_answer", http.StatusBadRequest)
	case errors.Is(err, recommendation.ErrRevised):
		denyCode(w, "the database or action changed, refresh and review it again",
			"content_changed", http.StatusConflict)
	case errors.Is(err, store.ErrNotPending):
		denyCode(w, "the action is no longer awaiting approval", "not_pending",
			http.StatusConflict)
	default:
		internalError(w, r, "confirming rejection, refresh approvals before retrying", err)
	}
}
