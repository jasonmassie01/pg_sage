package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/pg-sage/sidecar/internal/recommendation"
)

// ProposalRef is the immutable part of an approval. It can cross the
// pending, scheduled and claimed transitions without capturing mutable
// lifecycle fields. The digest covers the exact operations and limits.
type ProposalRef struct {
	Kind        string `json:"kind"`
	ID          int64  `json:"id"`
	QueueID     int    `json:"queue_id"`
	DatabaseID  int    `json:"database_id,omitempty"`
	Revision    int    `json:"revision,omitempty"`
	ContentHash string `json:"content_hash"`
	EvidenceID  int    `json:"finding_id"`
	Origin      string `json:"origin"`
	Digest      string `json:"digest"`
}

func (a QueuedAction) ProposalRef() ProposalRef {
	ref := ProposalRef{Kind: "finding", ID: int64(a.FindingID), EvidenceID: a.FindingID,
		QueueID: a.ID, DatabaseID: derefInt(a.DatabaseID), Origin: a.ProposedVia,
		ContentHash: a.ContentHash, Revision: derefInt(a.RecommendationRevision)}
	switch {
	case a.RecommendationID != nil:
		ref.Kind, ref.ID = "recommendation", *a.RecommendationID
	case a.RevertsActionID != nil:
		ref.Kind, ref.ID = "recovery", *a.RevertsActionID
	case a.ActionType == "restore_dropped_index":
		ref.Kind, ref.ID = "recovery", restoreSourceID(a.IdentityKey)
	case strings.HasPrefix(a.IdentityKey, "plan_step:"):
		ref.Kind, ref.ID = "plan_step", int64(a.ID)
	}
	digest := sha256.New()
	// PostgreSQL text values cannot contain a zero byte.
	for _, part := range append([]string{"proposal-v1", ref.Kind, strconv.FormatInt(ref.ID, 10),
		strconv.Itoa(a.ID), strconv.Itoa(a.FindingID), strconv.Itoa(ref.DatabaseID),
		strconv.Itoa(ref.Revision), ref.ContentHash, ref.Origin, a.ProposedBy, a.PrincipalID,
		a.ActionType, a.ActionRisk, a.IdentityKey, a.PolicyDecision, a.PreconditionHash,
		a.ProposedSQL, a.RollbackSQL, strconv.FormatInt(a.ExpiresAt.UnixMicro(), 10)},
		a.Guardrails...) {
		digest.Write([]byte(part))
		digest.Write([]byte{0})
	}
	ref.Digest = hex.EncodeToString(digest.Sum(nil))
	if ref.ContentHash == "" {
		ref.ContentHash = ref.Digest
	}
	return ref
}

// restoreSourceID is the drop a restore card restores, named by its
// identity key restore_dropped_index:action:<id>. Any other key names no
// action (0): every recovery check compares the reference with a positive
// source action, so such a card is refused.
func restoreSourceID(key string) int64 {
	raw, ok := strings.CutPrefix(key, "restore_dropped_index:action:")
	if !ok {
		return 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

type expectedProposalKey struct{}

// WithExpectedProposal carries the earlier card or gate read into the
// decision transaction. A later read must never replace an earlier one.
func WithExpectedProposal(ctx context.Context, ref ProposalRef) context.Context {
	if ctx.Value(expectedProposalKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, expectedProposalKey{}, ref)
}

func checkExpectedProposal(ctx context.Context, a QueuedAction) error {
	ref, ok := ctx.Value(expectedProposalKey{}).(ProposalRef)
	if ok && ref != a.ProposalRef() {
		return recommendation.ErrRevised
	}
	return nil
}
