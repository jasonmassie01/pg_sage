package modelgate

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/review/scorecard"
)

// qualification is attached to the approved evaluation in the same database.
// No action outside this evidence scope inherits an approval.
type qualification struct {
	Database string   `json:"database"`
	Actions  []string `json:"actions"`
}

func (q qualification) equal(o qualification) bool {
	return q.Database == o.Database && slices.Equal(q.Actions, o.Actions)
}

// Evaluate every action separately. Only actions in the first review can
// have a decision in every review of this model's configured window.
func qualifiedActions(reviews []scorecard.Review, model string, t Thresholds) []string {
	if len(reviews) < t.MinReviews {
		return nil
	}
	actions := []string{}
	window := make([]scorecard.Review, len(reviews))
	for action := range reviews[0].ByAction {
		for i, r := range reviews {
			window[i] = scorecard.Review{Run: r.Run, ByOrigin: r.ByAction[action]}
		}
		if EvaluateM1(EvidenceFor(window, model, t), t).Eligible {
			actions = append(actions, action)
		}
	}
	slices.Sort(actions)
	return actions
}

func (g *Gate) measure(ctx context.Context, tx pgx.Tx, res *Result) error {
	th := g.opts.Thresholds
	// A small configured minimum must still be able to accumulate enough
	// observations for useful intervals. G-M2 keeps its original window.
	limit := max(th.MinReviews, DefaultThresholds().MinReviews)
	sc, err := scorecard.NewStore(tx).ReadForGate(ctx, g.database, res.Model, limit,
		g.opts.Fixtures)
	if err != nil {
		return fmt.Errorf("model gate: read the scorecard of %s: %w", g.database, err)
	}
	res.Evidence = EvidenceFor(sc.PerReview, res.Model, th)
	res.M2 = EvaluateM2(res.Evidence, th)
	if sc.Reviews > th.MinReviews {
		only := res.Evidence.ModelOnlyAccepted
		th.MinReviews = sc.Reviews
		res.Evidence = EvidenceFor(sc.PerReview, res.Model, th)
		res.Evidence.ModelOnlyAccepted = only
	}
	res.M1 = EvaluateM1(res.Evidence, th)
	if res.M1.Eligible {
		res.Scope = qualification{Database: g.database,
			Actions: qualifiedActions(sc.PerReview, res.Model, th)}
		if len(res.Scope.Actions) == 0 {
			res.M1.Eligible = false
			res.M1.Reason = "no action type qualifies independently in this database"
		}
	}
	return nil
}

func (g *Gate) checkApproval(ctx context.Context, tx pgx.Tx, row Row) error {
	if row.Thresholds != g.opts.Thresholds || !row.Thresholds.valid() ||
		row.Scope.Database != g.database || len(row.Scope.Actions) == 0 {
		return fmt.Errorf("%w: gate settings or scope changed", ErrStale)
	}
	res := Result{Model: row.Model}
	if err := g.measure(ctx, tx, &res); err != nil {
		return err
	}
	if !res.M1.Eligible || res.Evidence != row.Evidence || !res.Scope.equal(row.Scope) {
		return fmt.Errorf("%w: qualification evidence changed", ErrStale)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return fmt.Errorf("model gate: read the approval time: %w", err)
	}
	if elapsed := now.Sub(row.EvaluatedAt); elapsed < 0 || elapsed >= time.Hour {
		return fmt.Errorf("%w: evaluation outside its one-hour validity", ErrStale)
	}
	return nil
}
