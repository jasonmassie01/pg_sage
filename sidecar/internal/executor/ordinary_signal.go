package executor

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/pg-sage/sidecar/internal/backendguard"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

type signalReviewKey struct{}

// WithReviewedSignalGeneration carries the observation the operator saw.
// A submitted value only binds evidence. Authorization still comes from
// the operator, database scope, policy and live statement checks.
func WithReviewedSignalGeneration(ctx context.Context, generation string) context.Context {
	if generation == "" {
		return ctx
	}
	return context.WithValue(ctx, signalReviewKey{}, generation)
}

func reviewSignalAgain() error {
	return fmt.Errorf("%w. Review the current session and confirm its signal_generation",
		ErrBackendEvidenceStale)
}

// Check the actual stored detail, even between the finding refresh and
// recommendation writes. Never infer the reviewed target from a PID alone.
func (e *Executor) reviewedSignal(ctx context.Context, sql string,
	f manualFinding) (string, error) {
	op, _, signal := parseBackendSignal(sql)
	if !signal {
		return "", nil
	}
	gen := backendguard.SignalGeneration(e.databaseName, f.category, sql, f.detail)
	var observed struct {
		Generation string                    `json:"signal_generation"`
		State      string                    `json:"root_blocker_state"`
		Witness    *backendguard.LockWitness `json:"lock_witness"`
	}
	if gen == "" || json.Unmarshal(f.detail, &observed) != nil || observed.Generation != gen {
		return "", reviewSignalAgain()
	}
	allowed := op == "cancel" && (observed.State == "active" || observed.Witness != nil) ||
		op == "terminate" && observed.State == "idle in transaction"
	if f.category == "lock_chain" && !allowed {
		return "", reviewSignalAgain()
	}
	if q, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); ok {
		// claimOperator checks this exact approved revision against gen
		// before the compare-and-set. Legacy unbound items need fresh review.
		if e.recs == nil || q.RecommendationID == nil || q.RecommendationRevision == nil ||
			q.ContentHash == "" || q.ActionType != ActionTypeForSQL(sql) {
			return "", reviewSignalAgain()
		}
	} else if ctx.Value(signalReviewKey{}) != gen {
		return "", reviewSignalAgain()
	}
	return gen, nil
}

func recommendedGeneration(c *recommendation.Candidate) string {
	if c == nil {
		return ""
	}
	g, _ := c.Current.Preconditions[backendguard.GenerationField].(string)
	return g
}
