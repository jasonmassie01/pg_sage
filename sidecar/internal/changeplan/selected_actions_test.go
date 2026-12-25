package changeplan

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// The UI's list is a ceiling, never an exemption from a live policy hold.
// Read the decision like a client, including the distinction between omitted
// and malformed lists. Database cases cover interleaving and persistence.
func selectActions(t *testing.T, hash string, mode Mode, raw string) Decision {
	t.Helper()
	d := decide3(hash, mode, 0)
	if err := json.Unmarshal([]byte(`{"action_ordinals":`+raw+`}`), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSelectedActionsLimits(t *testing.T) {
	for _, raw := range []string{"[]", "[0]", "[-1]", "[51]", "[1,1]", "[2,1]", "[1,3,2]"} {
		d := selectActions(t, "hash", ModeStep, raw)
		if got := decisionCode(d.Check()); got != "invalid_action_ordinals" {
			t.Errorf("input %s: expected ordinal refusal, got %q", raw, got)
		}
	}
	all := selectActions(t, "hash", ModeAll, "[1]")
	to := selectActions(t, "hash", ModeUpTo, "[1]")
	to.UpTo = 2
	for _, d := range []Decision{all, to} {
		if got := decisionCode(d.Check()); got != "invalid_action_ordinals" {
			t.Errorf("conflicting modes allowed: %s -> %q", d.Mode, got)
		}
	}
	d := selectActions(t, "hash", ModeStep, "[1,50]")
	if err := d.Check(); err != nil {
		t.Errorf("first and last rejected: %v", err)
	}
	if _, err := d.forPlan(49); decisionCode(err) != "invalid_action_ordinals" {
		t.Errorf("choice past the plan accepted: %v", err)
	}
	if got, err := d.forPlan(50); err != nil || got.Mode != ModeStep {
		t.Errorf("unexpected limit result %s, %v", got.Mode, err)
	}
}

func TestSelectedActionsDoNotGrow(t *testing.T) {
	f := defaultCaps(t, "frozen_authority")
	p := mustCreate(t, f.store, modelPlan())
	f.setOrigin(p, 1, "generator", "indexes")
	d := selectActions(t, p.PlanHash, ModeStep, "[1,2]")
	if _, err := f.store.ApproveWith(f.ctx, p.ID, d, 7); !errors.Is(err, ErrInvalidDecision) {
		t.Fatalf("ineligible model step accepted, got %v", err)
	}
	chosen := selectActions(t, p.PlanHash, ModeStep, "[1]")
	a, err := f.store.ApproveWith(f.ctx, p.ID, chosen, 7)
	if err != nil || a.ID <= 0 || a.Mode != ModeStep {
		t.Fatalf("bounded approval failed: %+v %v", a, err)
	}
	f.setOrigin(p, 2, "generator", "indexes")
	got := f.runUntil(p.ID, "improved", 8)
	if got.Steps[0].Runtime.State != StateKept ||
		got.Steps[1].Runtime.State != StateAwaitingApproval ||
		f.manual.callCount() != 1 || len(f.queueItems(p.ID)) != 1 {
		t.Fatalf("reviewed scope was lost: %s %s, %d calls, %d queued",
			got.Steps[0].Runtime.State, got.Steps[1].Runtime.State,
			f.manual.callCount(), len(f.queueItems(p.ID)))
	}
	if !strings.Contains(got.Steps[1].Runtime.StateReason, "separate") {
		t.Fatalf("no explanation after authority changed: %q", got.Steps[1].Runtime.StateReason)
	}
}

func TestSelectedActionsNewHoldStillWins(t *testing.T) {
	f := defaultCaps(t, "late_hold")
	p := mustCreate(t, f.store, modelPlan())
	f.setOrigin(p, 1, "generator", "indexes")
	d := selectActions(t, p.PlanHash, ModeStep, "[1]")
	if a, err := f.store.ApproveWith(f.ctx, p.ID, d, 7); err != nil || a.ID <= 0 {
		t.Fatalf("initial decision missing: %+v %v", a, err)
	}
	detail, err := f.store.Detail(f.ctx, p.ID)
	if err != nil || len(detail.Coverage) != 2 || !detail.Coverage[0].Covered {
		t.Fatalf("initial coverage lost: %+v %v", detail.Coverage, err)
	}
	tag, err := f.pool.Exec(f.ctx, "DELETE FROM sage.plan_step_origin WHERE plan_id=$1", p.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("fixture: %v, removed %d", err, tag.RowsAffected())
	}
	f.tick()
	got := f.get(p.ID).Steps[0].Runtime
	if got.State != StateAwaitingApproval || !strings.Contains(got.StateReason, ReasonModelOrigin) ||
		f.manual.callCount() != 0 || len(f.queueItems(p.ID)) != 0 {
		t.Fatalf("late hold ignored: %+v", got)
	}
}

func TestSelectedActionsSerializesDecisionAndScope(t *testing.T) {
	f := newEngineFixture(t, "approved_subset")
	p := mustCreate(t, f.store, threeStepPlan())
	d := selectActions(t, p.PlanHash, ModeStep, "[1,3]")
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := f.store.ApproveWith(f.ctx, p.ID, d, 7)
			if err != nil || a.ID <= 0 || a.Mode != ModeStep {
				t.Errorf("concurrent decision %d: %+v (%v)", i, a, err)
			}
		}()
	}
	wg.Wait()
	detail, err := f.store.Detail(f.ctx, p.ID)
	if err != nil || len(detail.Approvals) != 1 || len(detail.Coverage) != 3 ||
		!detail.Coverage[0].Covered || detail.Coverage[1].Covered || !detail.Coverage[2].Covered {
		t.Fatalf("incorrect persisted coverage: %+v (%v)", detail.Coverage, err)
	}
	row := detail.Approvals[0]
	wire, err := json.Marshal(row)
	if err != nil || !strings.Contains(string(wire), `"action_ordinals":[1,3]`) {
		t.Fatalf("missing grant scope: %s %v", wire, err)
	}
	events := f.events(p.ID)
	last := events[len(events)-1]
	if last.Kind != EventApproved || fmt.Sprint(last.Detail["action_ordinals"]) != "[1 3]" ||
		countKind(events, EventApproved) != 1 {
		t.Fatalf("lost or duplicate decision receipt: %+v", last)
	}
	next := selectActions(t, p.PlanHash, ModeStep, "[3]")
	a, err := f.store.ApproveWith(f.ctx, p.ID, next, 7)
	if err != nil || a.ID == row.ID {
		t.Fatalf("different grant treated as a retry: %+v %v", a, err)
	}
	detail, err = f.store.Detail(f.ctx, p.ID)
	if err != nil || len(detail.Approvals) != 2 || detail.Approvals[0].VoidedAt == nil ||
		detail.Coverage[0].Covered || !detail.Coverage[2].Covered {
		t.Fatalf("old grant still live: %+v (%v)", detail.Coverage, err)
	}
}

func TestSelectedActionsCannotApproveHeldOrNonAction(t *testing.T) {
	f := newEngineFixture(t, "selected_class")
	p := threeStepPlan()
	p.Steps[2].Setting = "shared_buffers"
	p.Steps[2].ProposedSQL = "ALTER SYSTEM SET shared_buffers = '128MB'"
	p.Steps[2].RollbackSQL = "ALTER SYSTEM RESET shared_buffers"
	stored := mustCreate(t, f.store, p)
	for _, raw := range []string{"[1,3]", "[4]"} {
		d := selectActions(t, stored.PlanHash, ModeStep, raw)
		if a, err := f.store.ApproveWith(f.ctx, stored.ID, d, 7); a.ID != 0 ||
			decisionCode(err) != "invalid_action_ordinals" {
			t.Errorf("selected %s, expected refusal %d: %v", raw, a.ID, err)
		}
	}
	if got := f.get(stored.ID).Status; got != StatusProposed {
		t.Errorf("invalid action granted status %s", got)
	}
}

func TestSelectedActionsCannotCoverPeopleOrChecks(t *testing.T) {
	f := newEngineFixture(t, "selected_non_action")
	for _, step := range []Step{checkStep(3, ""), operatorStep(3)} {
		p := threeStepPlan()
		p.Steps[2] = step
		stored := mustCreate(t, f.store, p)
		d := selectActions(t, stored.PlanHash, ModeStep, "[1,3]")
		a, err := f.store.ApproveWith(f.ctx, stored.ID, d, 7)
		if a.ID != 0 || decisionCode(err) != "invalid_action_ordinals" {
			t.Errorf("non-action %s in selection: %d (%v)", step.Kind, a.ID, err)
		}
	}
}
