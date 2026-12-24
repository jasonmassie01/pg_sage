package changeplan

import (
	"errors"
	"strings"
	"testing"
)

// A declaration is not evidence of what the submitted SQL does. Validation
// uses the same contract as execution, even when both commands are allowed.
func TestStageIdentityBeforeProposal(t *testing.T) {
	p := threeStepPlan()
	p.Steps[1].ProposedSQL = terminateStep(2).ProposedSQL
	problems := validate(t, p, newFakeResolver())
	for _, got := range problems {
		if got.Code == "action_type_mismatch" && got.Ordinal == 2 &&
			strings.Contains(got.Detail, "terminate_backend") && !strings.Contains(got.Detail, "4242") {
			return
		}
	}
	t.Fatalf("missing safe and specific action mismatch: %+v", problems)
}

func TestStageIdentityOwnApprovalReasonSurvivesBeforeDecision(t *testing.T) {
	s := terminateStep(1)
	must, why := NeedsOwnApproval(s, nil)
	c := stepCoverage(s, nil, false, nil, "")
	if !must || why == "" || c.Reason != why || !c.NeedsOwnApproval || c.Covered {
		t.Fatalf("want separate approval because %q before a decision, got %+v", why, c)
	}
	hold := stepCoverage(analyzeStep(1), nil, false, nil, "Model suggestion")
	if hold.Reason != "Model suggestion" || !hold.NeedsOwnApproval || hold.Covered {
		t.Fatalf("the model hold was lost before review: %+v", hold)
	}
	normal := stepCoverage(analyzeStep(1), nil, false, nil, "")
	if normal.Covered || normal.NeedsOwnApproval || !strings.Contains(normal.Reason, "no live") {
		t.Fatalf("normal stage unexpectedly covered: %+v", normal)
	}
}

// Model an older but self-consistently hashed record. SQL is only fixture
// data. A mismatch must never make it as far as the executor.
func legacyIdentity(t *testing.T, f *engineFixture, approved bool) Plan {
	t.Helper()
	input := chain(1, 101)
	var p Plan
	if approved {
		p = f.approved(input)
	} else {
		p = mustCreate(t, f.store, input)
	}
	return markLegacyIdentity(t, f, p, approved)
}

func markLegacyIdentity(t *testing.T, f *engineFixture, p Plan, approved bool) Plan {
	t.Helper()
	s := &p.Steps[len(p.Steps)-1]
	s.ProposedSQL = terminateStep(1).ProposedSQL
	p.PlanHash = PlanHash(p)
	set := func(sql string, args ...any) {
		t.Helper()
		result, err := f.pool.Exec(f.ctx, sql, args...)
		if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("fixture changed %d rows (%v)", result.RowsAffected(), err)
		}
	}
	set("UPDATE sage.plan_step SET proposed_sql = $1 WHERE id = $2", s.ProposedSQL, s.ID)
	set("UPDATE sage.plan SET plan_hash = $1 WHERE id = $2", p.PlanHash, p.ID)
	if approved {
		set("UPDATE sage.plan_approval SET plan_hash = $1 WHERE plan_id = $2", p.PlanHash, p.ID)
	}
	return f.get(p.ID)
}

func TestStageIdentityExistingApproval(t *testing.T) {
	f := newEngineFixture(t, "identity_legacy")
	p := legacyIdentity(t, f, true)
	if err := f.store.Verify(f.ctx, p.ID); !errors.Is(err, ErrNotApproved) ||
		!strings.Contains(err.Error(), "step 1") || strings.Contains(err.Error(), "4242") {
		t.Errorf("mismatched plan allowed to advance or detail leaked: %v", err)
	}
	sa, err := f.store.ApproveStep(f.ctx, p.ID, p.Steps[0].ID, p.PlanHash, 11, ViaCLI)
	if !errors.Is(err, ErrNotApprovable) || sa.ID != 0 {
		t.Fatalf("unexpected step decision %+v (%v)", sa, err)
	}
}

func TestStageIdentityApprovalCannotCoverStoredMismatch(t *testing.T) {
	f := newEngineFixture(t, "identity_proposed")
	p := legacyIdentity(t, f, false)
	for _, mode := range []Mode{ModeAll, ModeStep} {
		decision := decide3(p.PlanHash, mode, 0)
		a, err := f.store.ApproveWith(f.ctx, p.ID, decision, 9)
		if !errors.Is(err, ErrNotApprovable) || a.ID != 0 {
			t.Errorf("mode %q accepted mismatched SQL: %+v (%v)", mode, a, err)
		}
	}
	if got, err := f.store.Approvals(f.ctx, p.ID); len(got) != 0 || err != nil {
		t.Fatalf("approval side effect %+v (%v)", got, err)
	}
	if status := f.get(p.ID).Status; status != StatusProposed {
		t.Fatalf("plan changed to %s without a valid decision", status)
	}
}

func TestStageIdentityBeforeStart(t *testing.T) {
	f := newEngineFixture(t, "identity_void")
	p := legacyIdentity(t, f, true)
	f.tick()
	got := f.get(p.ID)
	if got.Status != StatusVoided || got.Steps[0].Runtime.State != StatePending ||
		len(f.queueItems(p.ID)) != 0 {
		t.Fatalf("mismatched plan advanced to %s, step %s", got.Status, got.Steps[0].Runtime.State)
	}
	events := f.events(p.ID)
	last := events[len(events)-1]
	if last.Kind != EventVoided || last.Detail["reason"] != "action_type_mismatch" {
		t.Fatalf("missing mismatch event: %+v", last)
	}
}

func TestStageIdentityDoesNotSuppressPriorRecovery(t *testing.T) {
	f := newEngineFixture(t, "identity_recovery")
	p := f.approved(chain(2, 101))
	for range 5 {
		f.tick()
		if f.stepAt(p.ID, 1).Runtime.State == StateJudging {
			break
		}
	}
	if f.judgeAll(p.ID, "regressed", "rollback_failed") != 1 {
		t.Fatal("expected one action already under review")
	}
	markLegacyIdentity(t, f, f.get(p.ID), true)
	f.tick()
	got := f.get(p.ID)
	if got.Steps[0].Runtime.State != StateFailed || got.Steps[1].Runtime.State != StatePending {
		t.Fatalf("prior recovery lost or later step ran: %+v", got.Steps)
	}
}
