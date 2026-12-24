package coordinator

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

// breakerModel is a primary review model whose breaker opens and closes.
type breakerModel struct {
	*previewModel
	open atomic.Bool
}

func (m *breakerModel) IsCircuitOpen() bool { return m.open.Load() }

// A claim made while the primary's breaker was open records the fallback.
func flippingRoute(c *Coordinator) *breakerModel {
	primary := &breakerModel{previewModel: &previewModel{}}
	primary.open.Store(true)
	c.Model = modelpass.Deps{Model: primary, ModelName: "review-model",
		Fallback: &previewModel{}, FallbackName: "general-model",
		Store: modelpass.NewStore(c.Pool)}
	return primary
}

// A breaker that closes before an hourly wake is no configuration change: the
// wake keeps the route its claim recorded instead of ending policy_changed.
func TestObservationWakeSurvivesFallbackFlip(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	primary := flippingRoute(c)
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil || ep.ClaimedModel != "general-model" {
		t.Fatalf("claim on the fallback: %+v %v", ep, err)
	}
	if err = ep.finish(ctx, "waiting_observation", "history"); err != nil {
		t.Fatal(err)
	}
	// The earlier analysis is kept: the wake only rereads the telemetry.
	if _, err = c.Pool.Exec(ctx, `UPDATE sage.review_investigation
  SET pack_hash=repeat('a',64),report='{"analysis":{}}' WHERE run_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	primary.open.Store(false)
	if err = Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
		t.Fatal(err)
	}
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "waiting_observation")
	if strings.Contains(v.Reason, "changed") || v.Revision <= ep.Revision {
		t.Fatalf("wake after the breaker closed: %+v", v)
	}
	for _, s := range v.Stages {
		if strings.Contains(string(s.Output), "policy_changed") {
			t.Fatalf("breaker flip read as a policy change: %+v", s)
		}
	}
}

// The proposal recovery on Resume must find a run concluded on the fallback
// after the primary recovers.
func TestProposalRecoverySurvivesFallbackFlip(t *testing.T) {
	c, id := pilotDatabase(t)
	seed.Operator(t, c.Pool)
	c.Config.Review.ModelPass = config.ReviewModelPassOff
	c.Config.Review.DeepReview.ProposalsEnabled = true
	primary := flippingRoute(c)
	before := interruptProposalReceipt(t, c, id)
	primary.open.Store(false)
	if err := c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkProposalDelivery(t, c, before, 1)
}

// switchModel is a primary review model an operator can turn off.
type switchModel struct {
	*previewModel
	enabled atomic.Bool
}

func (m *switchModel) IsEnabled() bool { return m.enabled.Load() }

// A real change of the configured route still invalidates the claim: a route
// removed from the configuration, or the claimed model turned off.
func TestChangedRouteStillEndsPolicyChanged(t *testing.T) {
	for _, change := range []string{"removed", "disabled"} {
		t.Run(change, func(t *testing.T) {
			c, id := fixture(t)
			ctx := t.Context()
			primary := &switchModel{previewModel: &previewModel{}}
			primary.enabled.Store(change == "disabled")
			c.Model = modelpass.Deps{Model: primary, ModelName: "review-model",
				Fallback: &previewModel{}, FallbackName: "general-model",
				Store: modelpass.NewStore(c.Pool)}
			ep, err := c.claim(ctx, id)
			if err != nil || ep == nil {
				t.Fatalf("claim: %+v %v", ep, err)
			}
			if err = ep.finish(ctx, "waiting_observation", "history"); err != nil {
				t.Fatal(err)
			}
			if change == "removed" {
				c.Model = modelpass.Deps{Model: &previewModel{}, ModelName: "review-model",
					Store: modelpass.NewStore(c.Pool)}
			}
			primary.enabled.Store(false)
			if err = Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
				t.Fatal(err)
			}
			if err = c.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			v := readEpisode(t, c, id, "inconclusive")
			if !strings.Contains(v.Reason, "changed") {
				t.Fatalf("%s route kept the claim: %+v", change, v)
			}
		})
	}
}
