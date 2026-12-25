package coordinator

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
)

// Reclaim tests elsewhere cover concurrent owners. The initial pack here
// closes an hour earlier than the eventual discovery, as a cold start would.
func TestPilotFreshPackOnLaterObservation(t *testing.T) {
	for _, mode := range []string{"fresh", "exhausted", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			c, id := pilotDatabase(t)
			ctx := t.Context()
			c.Config.Review.DeepReview.ProposalsEnabled = true
			c.Config.Review.ModelPass = "off"
			old := waitForHourlyEvidence(t, c, id)
			switch mode {
			case "exhausted":
				if _, err := c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET remaining_calls=2
    WHERE run_id=$1`, id); err != nil {
					t.Fatal(err)
				}
			case "disabled":
				c.Config.Review.DeepReview.ProposalsEnabled = false
			}
			if err := Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
				t.Fatal(err)
			}
			c.Owner = "new-leader"
			if err := c.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			v, err := Latest(ctx, c.Pool, c.Database)
			if err != nil || v == nil || v.Usage.Runs != 0 {
				t.Fatalf("resumed view %+v %v", v, err)
			}
			if mode != "fresh" {
				if v.State != "inconclusive" || v.Plan != nil || v.Pack != old {
					t.Fatalf("unexpected dispatch on %s: %+v", mode, v)
				}
				return
			}
			if v.State != "concluded" || v.Plan == nil || v.Plan.Status != "proposed" ||
				v.Pack == old || v.Discovery.To == nil || v.Revision < 2 {
				t.Fatalf("observation lost its plan %s %s %+v", v.State, v.Reason, v.Plan)
			}
			checkReboundPack(t, c, old, v)
		})
	}
}

func waitForHourlyEvidence(t *testing.T, c *Coordinator, id int64) string {
	t.Helper()
	ctx := t.Context()
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("initial claim: %v", err)
	}
	if err = e.stage(ctx, time.Now(), "grade", "done", "initial", id); err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	p, err := e.capturePack(ctx, end)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.assess(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if err = e.finish(ctx, "waiting_observation", "pending a complete hour"); err != nil {
		t.Fatal(err)
	}
	return e.Pack
}

func checkReboundPack(t *testing.T, c *Coordinator, old string, v *View) {
	t.Helper()
	ctx := t.Context()
	_, p, err := workpack.Load(ctx, c.Pool, v.Pack)
	if err != nil || p == nil || !p.Window.To.Equal(*v.Discovery.To) {
		t.Fatalf("wrong bound pack %s %v", v.Pack, err)
	}
	if _, _, err = workpack.Load(ctx, c.Pool, old); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = c.Pool.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(output->>'previous'=$2
 AND output->>'current'=$3) AND NOT EXISTS(SELECT FROM sage.action_queue)
 FROM sage.review_stage_run WHERE run_id=$1 AND stage='pack_refresh'`,
		v.RunID, old, v.Pack).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("lost refresh lineage %t %v", ok, err)
	}
}
