package coordinator

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/plan"
)

type localGenerator struct {
	name  string
	err   error
	calls int
}

func (g *localGenerator) Name() string { return g.name }
func (g *localGenerator) Generate(ctx context.Context, _ *workpack.Pack, _ candidate.Env) (
	[]candidate.Candidate, candidate.Coverage, error) {
	g.calls++
	return nil, candidate.Coverage{Status: "complete"}, g.err
}

func TestGeneratorFailureIsScopedToItsEvidence(t *testing.T) {
	c, id := fixture(t)
	ep, err := c.claim(t.Context(), id)
	if err != nil || ep == nil {
		t.Fatalf("claim: %v", err)
	}
	a := &localGenerator{name: "indexes", err: errors.New("private observation")}
	b := &localGenerator{name: "capacity"}
	_, err = ep.runGenerators(t.Context(), nil, []candidate.Generator{a, b})
	if err != nil || a.calls != 1 || b.calls != 1 {
		t.Fatalf("calls %d/%d: %v", a.calls, b.calls, err)
	}
	view, err := ByID(t.Context(), c.Pool, c.Database, id)
	if err != nil || view == nil {
		t.Fatalf("read %v", err)
	}
	states := map[string]string{}
	for _, stage := range view.Stages {
		states[stage.Name] = stage.State
	}
	if states["indexes"] != "failed" || states["capacity"] != "done" || states["candidates"] != "partial" {
		t.Errorf("wrong coverage %+v", states)
	}
}

func TestMeasuredReviewUsesProductionAdapters(t *testing.T) {
	c, id := fixture(t)
	ep, err := c.claim(t.Context(), id)
	if err != nil || ep == nil {
		t.Fatalf("claim: %v", err)
	}
	tools := ep.measurements()
	if tools.indexes == nil || tools.ladder == nil || tools.forecasts == nil || len(ep.generators()) != 7 {
		t.Fatal("incomplete production review tools")
	}
	if _, err := tools.ladder.Predict(t.Context(), plan.Proposal{ActionType: "vacuum"}); !errors.Is(err, plan.ErrNoTier) {
		t.Errorf("unexpected proof of non-index change %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g := &localGenerator{name: "indexes"}
	if _, err := ep.runGenerators(ctx, nil, []candidate.Generator{g}); err == nil || g.calls != 0 {
		t.Fatalf("ran after cancellation: %v, %d", err, g.calls)
	}
}
