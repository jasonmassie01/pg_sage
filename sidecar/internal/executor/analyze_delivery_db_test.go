package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/verify"
)

func TestAnalyzeProofWithheldReasonIsActionableAndScoped(t *testing.T) {
	j := newAnalyzeJob(t)
	ctx := t.Context()
	p, role := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("annotify"))
	j.exec.WithActionPool(p)
	var decision int64
	err := j.pool.QueryRow(ctx, `INSERT INTO sage.decision
		(feature, intent, target_objects, verdict, risk_tier, reason, evidence_id)
		VALUES ('analyze','analyze',jsonb_build_array($1::text),'execute','safe',
		'authorized',$2) RETURNING id`, j.obj, "analyze-"+j.obj).Scan(&decision)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = j.pool.Exec(context.Background(), "DELETE FROM sage.decision WHERE id=$1", decision)
	})
	d := ActionPolicyDecision{DecisionID: decision, Decision: PolicyDecisionExecute}
	a, err := j.exec.admitAnalyze(ctx, j.sql, j.obj, nil, d)
	if a != nil || !errors.Is(err, ErrMaintenancePrivilegeMissing) {
		t.Fatalf("unprivileged decision returned %v, %v", a, err)
	}
	verdict, reason, detail := vpDecisionRow(t, ctx, j.pool, decision)
	need := "owner"
	if vpServerVersion(t, ctx, j.pool) >= maintainMinVersion {
		need = "MAINTAIN"
	}
	if verdict != "blocked" || reason != reasonCapabilityMissing ||
		!strings.Contains(detail, need) || strings.Contains(detail, role) {
		t.Fatalf("unexpected decision %s %s, guidance missing or unsafely scoped", verdict, reason)
	}
	j.untouched(t)
}

// Never send a live message. Observe exactly which events the production
// dispatcher would receive and verify the stored verdict independently.
func TestAnalyzeProofNoDeliveryOnUnknownExecution(t *testing.T) {
	j := newAnalyzeJob(t)
	ctx := t.Context()
	d := &mockDispatcher{}
	j.exec.WithDispatcher(d)
	p := analyzeExecution{Reason: "ANALYZE counters did not arrive"}
	before := map[string]any{"analyze_execution": p}
	j.exec.predictAction(ctx, j.sql, nil, before)
	raw, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	id := insertVerifiedAction(t, j.pool, verifiedActionRow{
		sql: j.sql, before: string(raw), executedAt: time.Now().UTC(),
	})
	f := analyzer.Finding{ObjectIdentifier: j.obj, RecommendedSQL: j.sql}
	sent := j.exec.reportClaimed(ctx, ctx, f, id, nil, before)
	o := storedOutcome(t, j.pool, id)
	if sent || len(d.events) != 0 || o.Verdict != verify.OutcomeUnverifiable || o.Reason != p.Reason {
		t.Fatalf("ambiguous execution, delivered=%v events=%d verdict=%q reason=%q",
			sent, len(d.events), o.Verdict, o.Reason)
	}
}

func TestAnalyzeProofOnlyConfirmedCycleDispatches(t *testing.T) {
	j := newAnalyzeJob(t)
	j.load(t, 10001)
	e := ceilingExecutor(j.pool, 2000)
	e.WithDatabaseName("dispatch")
	d := &mockDispatcher{}
	e.WithDispatcher(d)
	f := analyzer.Finding{Category: "stale_statistics", Title: "pending statistics",
		ObjectIdentifier: j.obj, ActionRisk: "safe", RecommendedSQL: j.sql}
	id, err := e.Apply(t.Context(), e.findingIntent(f, int64(j.id), false, nil))
	if err != nil || id <= 0 || len(d.events) != 1 || d.events[0].Type != "action_executed" {
		t.Fatalf("expected one actual execution event, got id=%d events=%d err=%v",
			id, len(d.events), err)
	}
	requireAnalyzeProof(t, j.pool, id, j.obj)
}

func TestAnalyzeProofReplayedIdentityChecksBothReceipts(t *testing.T) {
	p := freshAnalyzeExecution()
	target := p.Before.analyzeTarget
	for _, test := range []struct {
		name              string
		admission, effect uint32
		verdict           string
	}{
		{"same", target.Relation, target.Relation, verify.OutcomeImproved},
		{"admission", target.Relation + 1, target.Relation, verify.OutcomeUnverifiable},
		{"effect", target.Relation, target.Relation + 1, verify.OutcomeUnverifiable},
	} {
		a := analyzeAdmission{analyzeTarget: target}
		a.Relation = test.admission
		data, err := json.Marshal(effectTarget{Kind: "maintenance", Present: true,
			DatabaseOID: target.Database, TableOID: test.effect})
		if err != nil {
			t.Fatal(err)
		}
		s := immediateState{Admission: &a, Target: data, Analyze: &p}
		var o verify.Outcome
		s.judgeAnalyze(&o)
		if o.Verdict != test.verdict {
			t.Errorf("identity check %s produced %q, expected %q", test.name, o.Verdict, test.verdict)
		}
	}
}
