package changeplan

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// Inert text only. A plan step has no immutable backend and query starts.
// A fresh approval of the same process number cannot supply them either.
func TestSessionContractProposal(t *testing.T) {
	for _, action := range []string{"cancel", "terminate"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			for _, mode := range []string{"finding", "pack", "inverse"} {
				p := threeStepPlan()
				s := &p.Steps[0]
				sql := "SELECT pg_" + action + "_backend(4242)"
				if mode == "inverse" {
					s.RollbackSQL = sql
				} else {
					s.ActionType, s.ProposedSQL, s.RollbackSQL = action+"_backend", sql, ""
					s.OnUnverifiable = ActionKeep
				}
				if mode == "pack" {
					s.FindingID, s.EvidenceIDs = nil, []string{"setting/random_page_cost"}
				}
				problems := validate(t, p, newFakeResolver())
				if !hasCode(problems, "unbound_session", 1) {
					t.Errorf("%s accepted without session identity: %v", mode, codes(problems))
				}
				issue := ActionIssue(*s)
				if !strings.Contains(issue, "session") || strings.Contains(issue, "4242") ||
					!strings.Contains(issue, "query") || !strings.Contains(issue, "incident") {
					t.Errorf("missing safe next action for %s: %q", mode, issue)
				}
			}
		})
	}
}

func TestSessionContractOffers(t *testing.T) {
	for _, s := range []Step{terminateStep(3), actionStep("cancel_backend",
		"SELECT pg_cancel_backend(4242)", ""), moderate(3)} {
		s.Ordinal = 3
		if s.ActionType == "create_index_concurrently" {
			s.RollbackSQL = "SELECT pg_terminate_backend(4242)"
		}
		d := offerDetail(moderate(1), moderate(2), s)
		o := OfferForChat(d, "moderate")
		if o.All || o.Next || o.UpTo != 0 || o.BlockedAt != 3 ||
			!strings.Contains(o.Blocked, "session") || strings.Contains(o.Blocked, "4242") {
			t.Errorf("chat may only refuse a stale target: %+v", o)
		}
	}
	if got := ActionIssue(Step{}); got != "" {
		t.Errorf("unexpected warning for empty non-action: %s", got)
	}
	if got := ActionIssue(moderate(1)); got != "" {
		t.Errorf("ordinary action blocked: %s", got)
	}
}

// Write a self-consistent legacy record to the disposable database without
// using the public API. Do not send the proposed command to any executor.
func storedSignal(t *testing.T, f *engineFixture, approved, inverse bool) Plan {
	t.Helper()
	var p Plan
	if approved {
		p = f.approved(chain(2, 101))
	} else {
		p = mustCreate(t, f.store, chain(2, 101))
	}
	s := &p.Steps[1]
	if inverse {
		s.RollbackSQL = terminateStep(2).ProposedSQL
	} else {
		s.ActionType = "cancel_backend"
		s.ProposedSQL, s.RollbackSQL = "SELECT pg_cancel_backend(4242)", ""
	}
	p.PlanHash = PlanHash(p)
	set := func(sql string, args ...any) {
		t.Helper()
		result, err := f.pool.Exec(f.ctx, sql, args...)
		if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("stored fixture modified %d rows (%v)", result.RowsAffected(), err)
		}
	}
	set(`UPDATE sage.plan_step SET action_type=$1, proposed_sql=$2,
		rollback_sql=$3 WHERE id=$4`, s.ActionType, s.ProposedSQL, s.RollbackSQL, s.ID)
	set("UPDATE sage.plan SET plan_hash=$1 WHERE id=$2", p.PlanHash, p.ID)
	if approved {
		set("UPDATE sage.plan_approval SET plan_hash=$1 WHERE plan_id=$2", p.PlanHash, p.ID)
	}
	return f.get(p.ID)
}

func TestSessionContractApproval(t *testing.T) {
	f := newEngineFixture(t, "unbound_proposal")
	p := storedSignal(t, f, false, false)
	var wg sync.WaitGroup
	for _, d := range []Decision{decide3(p.PlanHash, ModeAll, 0),
		decide3(p.PlanHash, ModeUpTo, 1), decide3(p.PlanHash, ModeStep, 0)} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := f.store.ApproveWith(f.ctx, p.ID, d, 7)
			if !errors.Is(err, ErrNotApprovable) || a.ID != 0 ||
				!strings.Contains(err.Error(), "session") {
				t.Errorf("allowed %s on unbound plan or unclear refusal: %d (%v)", d.Mode, a.ID, err)
			}
		}()
	}
	wg.Wait()
	if got, err := f.store.Approvals(f.ctx, p.ID); err != nil || len(got) != 0 {
		t.Fatalf("unsafe approvals persisted: %+v (%v)", got, err)
	}
	if err := f.store.Reject(f.ctx, p.ID, "Rebuild the plan", 7); err != nil {
		t.Fatal(err)
	}
	if got := f.get(p.ID).Status; got != StatusRejected {
		t.Fatalf("rejection lost: %s", got)
	}
}

func TestSessionContractStopsOldApproval(t *testing.T) {
	for _, name := range []string{"signal", "inverse"} {
		t.Run(name, func(t *testing.T) {
			f := newEngineFixture(t, "unbound_"+name)
			p := storedSignal(t, f, true, name == "inverse")
			err := f.store.Verify(f.ctx, p.ID)
			if !errors.Is(err, ErrNotApproved) || !strings.Contains(err.Error(), "session") {
				t.Errorf("unexpected stored approval result: %v", err)
			}
			a, err := f.store.ApproveStep(f.ctx, p.ID, p.Steps[1].ID, p.PlanHash, 9, ViaCLI)
			if !errors.Is(err, ErrNotApprovable) || a.ID != 0 {
				t.Errorf("per-step bypass %d (%v)", a.ID, err)
			}
			f.tick()
			got := f.get(p.ID)
			if got.Status != StatusVoided || len(f.queueItems(p.ID)) != 0 ||
				got.Steps[0].Runtime.State != StatePending {
				t.Fatalf("approved plan advanced to %s, first step %s",
					got.Status, got.Steps[0].Runtime.State)
			}
			events := f.events(p.ID)
			last := events[len(events)-1]
			if last.Kind != EventVoided || last.Detail["reason"] != "unbound_session" {
				t.Errorf("unsafe legacy record was not explained: %+v", last)
			}
		})
	}
}

func TestSessionContractPriorWork(t *testing.T) {
	p := threeStepPlan()
	p.Steps[0], p.Steps[1].ID = terminateStep(1), 22
	p.Steps[0].ID = 11
	for _, id := range []int64{11, 22} {
		if err := verifyActionIdentity(p, id, ErrNotApproved); err != nil {
			t.Errorf("historical judgement blocked for step %d: %v", id, err)
		}
	}
	if err := verifyActionIdentity(p, 0, ErrNotApproved); !errors.Is(err, ErrNotApproved) {
		t.Errorf("new execution allowed: %v", err)
	}
}
