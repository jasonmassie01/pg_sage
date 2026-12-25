package executor

import (
	"context"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/verify"
	"testing"
	"time"
)

const roleMemorySQL = `ALTER ROLE "app" IN DATABASE "shop" SET work_mem = '64MB'`

func TestRoleMemoryNeedsApproval(t *testing.T) {
	f := analyzer.Finding{Category: "work_mem_promotion", ObjectType: "role", ObjectIdentifier: "app",
		RecommendedSQL: roleMemorySQL, ActionRisk: "moderate",
		RollbackSQL: `ALTER ROLE "app" IN DATABASE "shop" RESET work_mem`}
	for _, sql := range []string{f.RecommendedSQL, f.RollbackSQL} {
		if ValidateExecutorSQL(sql) != nil || ActionTypeForSQL(sql) != "promote_role_work_mem" ||
			verificationClass(sql) != verify.ClassGUC {
			t.Errorf("wrong admission for %s", sql)
		}
	}
	for _, level := range []string{policy.TrustObservation, policy.TrustAdvisory, policy.TrustAutonomous} {
		req := findingRequest(f, false)
		d := gateAt(level).Authorize(context.Background(), req)
		if req.Contract == nil || !slicesContainGuardrail(req.Contract.Guardrails) ||
			d.Verdict == policy.VerdictExecute {
			t.Errorf("level %s approved %+v", level, d)
		}
	}
}

func TestRoleMemoryJudgement(t *testing.T) {
	start := time.Unix(900, 0)
	b := outcomeBaseline{Metric: metricRoleSpills, At: start,
		Counters: map[string]float64{"daily_bytes": 10 << 30, "daily_calls": 100,
			"bytes": 20 << 30, "calls": 200, "epoch": 42, "dealloc": 5, "role": 19}}
	for _, tc := range []struct {
		hours            int
		gb, calls, epoch float64
		want             string
	}{
		{24, 4, 100, 42, verify.OutcomeImproved}, {24, 5, 100, 42, verify.OutcomeImproved},
		{24, 10, 100, 42, verify.OutcomeInsufficient}, {48, 20, 200, 42, verify.OutcomeNeutral},
		{24, 16, 100, 42, verify.OutcomeRegressed}, {24, 15, 100, 42, verify.OutcomeRegressed},
		{24, 1.5, 10, 42, verify.OutcomeInsufficient}, {24, 16, 100, 43, verify.OutcomeInsufficient},
		{24, 0, 0, 42, verify.OutcomeInsufficient}, {24, -1, 100, 42, verify.OutcomeInsufficient},
	} {
		now := map[string]float64{"bytes": (20 + tc.gb) * (1 << 30), "calls": 200 + tc.calls,
			"epoch": tc.epoch, "dealloc": 5, "role": 19}
		j := judgeOutcome(b, now, start.Add(time.Duration(tc.hours)*time.Hour))
		if j.Verdict != tc.want || j.Reason == "" {
			t.Errorf("%+v got %+v", tc, j)
		}
	}
}

func TestRoleMemorySavesNoSettingWhenProofMissing(t *testing.T) {
	p, _ := requireDB(t)
	db := budgetRoleSetup(t, p)
	before := roleSettings(t, p)
	e := roleBudgetExecutor(p)
	sql := `ALTER ROLE "` + budgetRole + `" IN DATABASE "` + db + `" SET work_mem = '40MB'`
	if c, err := runRoleBudget(t, e, sql); err == nil || c != nil {
		t.Fatalf("missing proof accepted: %+v %v", c, err)
	}
	if after := roleSettings(t, p); after != before {
		t.Errorf("before=%s after=%s", before, after)
	}
}
