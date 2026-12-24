package bridge_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

// Upgrade between discovery and first proposal. The operator must see the
// same threshold on the decision, on the plan and in the signed attribution.
// Concurrent handoffs use the same path in TestConcurrentPendingPlanAndReject.
func TestPilotPreservesWatchFromUnsignedDiscovery(t *testing.T) {
	for _, samples := range []int{15, 30, 29} {
		t.Run(fmt.Sprint(samples), func(t *testing.T) {
			f := review(t)
			ctx := t.Context()
			rewriteWatch(t, f, samples)
			if samples == 29 {
				link, err := bridge.Propose(ctx, f.Pool, f.Database, f.id, true)
				if err == nil || link != nil {
					t.Fatalf("unknown disclosure created a proposal: %+v %v", link, err)
				}
				f.assertIdle(t, 0)
				return
			}
			l := f.propose(t)
			p, err := f.store.Get(ctx, l.PlanID)
			want := cp.MinEvidence{MinCalls: 30, MinSamples: samples}
			if err != nil || len(p.Steps) != 1 || p.Steps[0].MinEvidence != want ||
				p.PlanHash != cp.PlanHash(p) || p.Steps[0].DeadlineMinutes != 60 {
				t.Fatalf("signed plan differs from disclosure: %+v %v", p, err)
			}
			f.approve(t, l)
			now := time.Now()
			engine := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
			if err := engine.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			f.assertAppliedOnce(t, l.PlanID)
		})
	}
}

func rewriteWatch(t *testing.T, f *fixture, samples int) {
	t.Helper()
	ctx := t.Context()
	var p evidence.Pilot
	err := f.Pool.QueryRow(ctx, `SELECT discovery->'pilot' FROM sage.review_investigation
 WHERE run_id=$1`, f.id).Scan(&p)
	if err != nil || p.Proposal == nil || !strings.Contains(p.Proposal.Verification, "15 samples") {
		t.Fatalf("missing current pilot watch: %+v %v", p, err)
	}
	p.Proposal.Verification = strings.Replace(p.Proposal.Verification, "15 samples",
		fmt.Sprintf("%d samples", samples), 1)
	p.Revision = ""
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	p.Revision = fmt.Sprintf("%x", sha256.Sum256(raw))
	f.revision = p.Revision
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := f.Pool.Exec(ctx, `WITH updated AS (
 UPDATE sage.review_investigation SET discovery=jsonb_set(discovery,'{pilot}',$2::jsonb)
 WHERE run_id=$1 RETURNING discovery,run_id,revision)
 UPDATE sage.review_stage_run s SET output=u.discovery FROM updated u
 WHERE s.run_id=u.run_id AND s.stage='discovery' AND s.attempt=u.revision`, f.id, string(raw))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewrite discovery: %v %v", tag, err)
	}
}
