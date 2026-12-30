package upgradecheck

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Routine coverage and database-default evidence are independent. This
// composition control does not claim a particular database fails restore.
func TestPG19ClusterScopeCompleteBlock(t *testing.T) {
	t.Parallel()
	one := 1
	c := clusterWire{Status: Block, Required: &one, Checked: 1, Defaults: true,
		Total: 1, Rows: []clusterHit{{stringMode, 1}}, Reason: "Replace the stored default."}
	b := withCluster(t, c, Check{})
	if b.Blockers.State != SectionKnown || len(b.Blockers.Unknown) != 0 ||
		len(b.Blockers.Items) != 1 || !hasCheckBlocker(b, clusterKey) ||
		b.Blockers.Items[0].Total != c.Total || !strings.Contains(b.Checklist[0].Detail, c.Reason) ||
		strings.Contains(strings.ToLower(b.Checklist[0].Detail), "incomplete") {
		t.Errorf("a confirmed blocker is not a coverage gap: %+v", b.Blockers)
	}
	for _, gap := range []func(*clusterWire){
		func(c *clusterWire) { c.Required = nil },
		func(c *clusterWire) { c.Checked = 0 },
		func(c *clusterWire) { c.Defaults = false },
		func(c *clusterWire) { c.Incomplete = true },
		func(c *clusterWire) { c.Total = 2 },
		func(c *clusterWire) { c.Rows = nil },
	} {
		partial := c
		gap(&partial)
		both := withCluster(t, partial, Check{})
		requireHonestBrief(t, both, 1)
		if !hasCheckBlocker(both, clusterKey) || !slices.Contains(both.Blockers.Unknown, clusterKey) {
			t.Errorf("missing a confirmed blocker or gap: %+v", both.Blockers)
		}
	}
}

// Inject cancellation at the end of the transaction's work. BuildBrief
// already has an outer guard. Run must also discard its own interrupted result.
func TestPG19ClusterScopeLateCancellation(t *testing.T) {
	d, _ := clusterSources(t)
	if clusterCurrent(t, d) {
		return
	}
	target := Target{Major: 19}
	for _, brief := range []bool{false, true} {
		ctx, cancel := context.WithCancel(d.ctx)
		called := false
		opts := Options{inTx: func(context.Context, pgx.Tx) {
			called = true
			cancel()
		}}
		if brief {
			b, err := BuildBrief(ctx, d.pool, target, BriefOptions{Options: opts})
			if !called || !errors.Is(err, context.Canceled) || b.Hash != "" || len(b.Checklist) > 0 {
				t.Errorf("cancelled brief returned %d steps, err=%v", len(b.Checklist), err)
			}
		} else {
			r, err := Run(ctx, d.pool, target, opts)
			if !called || !errors.Is(err, context.Canceled) || len(r.Checks) > 0 ||
				r.ClusterSettings != nil {
				t.Errorf("cancelled report returned %d checks, err=%v", len(r.Checks), err)
			}
		}
		cancel()
	}
}
