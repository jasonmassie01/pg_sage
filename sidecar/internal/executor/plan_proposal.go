package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/pg-sage/sidecar/internal/store"
)

type planCheckKey struct{}

// WithPlanPreflight carries the plan engine's bound evidence check into
// the final authorization stage. The executor keeps the target lease while
// it runs. Refusal leaves no execution attempt or action ledger entry.
func WithPlanPreflight(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, planCheckKey{}, check)
}

type reviewTargetKey struct{}

// WithReviewTarget passes the exact, approved query ID into verification.
// It grants no authority and is ignored outside a bound pilot approval.
func WithReviewTarget(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, reviewTargetKey{}, id)
}

func reviewTarget(ctx context.Context) int64 {
	a, _ := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	check, _ := ctx.Value(planCheckKey{}).(func(context.Context) error)
	if !pilotStep(a) || a.Status != "approved" || a.PreconditionHash == "" || check == nil {
		return 0
	}
	id, _ := ctx.Value(reviewTargetKey{}).(int64)
	return id
}

func pilotStep(a store.QueuedAction) bool {
	return strings.HasPrefix(a.IdentityKey, PlanStepIdentityPrefix) &&
		strings.HasPrefix(a.ProposedBy, "review-pilot:")
}

func checkPlanPreflight(ctx context.Context, before map[string]any) error {
	a, _ := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	check, _ := ctx.Value(planCheckKey{}).(func(context.Context) error)
	if marker, ok := ctx.Value(proposalKey{}).(planProposal); ok {
		before["plan_proposal"] = marker
	}
	if pilotStep(a) && reviewTarget(ctx) == 0 {
		return errors.New("review proposal lacks an approved revision, query or evidence check")
	}
	if check != nil {
		return check(ctx)
	}
	return nil
}

type proposalKey struct{}
type planProposal struct {
	Finding int    `json:"-"`
	PlanID  int64  `json:"plan_id"`
	StepID  int64  `json:"step_id"`
	Hash    string `json:"plan_hash"`
}

// WithPlanProposal marks the engine's claimed, exact plan step. Outside
// requests cannot execute a bridge finding through a separate action route.
func WithPlanProposal(ctx context.Context, finding int, plan, step int64,
	hash string) context.Context {
	return context.WithValue(ctx, proposalKey{}, planProposal{finding, plan, step, hash})
}

func requirePlanProposal(ctx context.Context, findingID int, detail json.RawMessage) error {
	marker, ok := ctx.Value(proposalKey{}).(planProposal)
	expected := planProposal{Finding: findingID}
	if !ok || marker.PlanID <= 0 || marker.StepID <= 0 || marker.Finding <= 0 || marker.Hash == "" ||
		json.Unmarshal(detail, &expected) != nil || marker != expected {
		return errors.New("an approved pack proposal can run only through its claimed plan step")
	}
	return nil
}
