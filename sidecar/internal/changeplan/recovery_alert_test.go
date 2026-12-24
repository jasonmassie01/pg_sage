package changeplan

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/verify"
)

// The index guard must refuse to drop another owner's replacement. That leaves
// recovery to an operator. Only notification transmission is replaced by a recorder.
func TestRecoveryAlertIdentityDriftAfterGuardrailVeto(t *testing.T) {
	r := newRealPlanOn(t, "recovery_alert_real")
	recorder := &fakeNotify{}
	r.engine.cfg.Notify = recorder
	r.engine.cfg.Verdicts = NewDBVerdicts(r.pool)
	p := r.fixture(t)
	r.tick(t)
	if !r.indexValid(t, "idx_plan_a") {
		t.Fatal("first index was not created")
	}
	s := mustGet(t, r.store, p.ID).Steps[0]
	seedCounterWindows(t, r.pool, *s.Runtime.ExecutedAt)
	r.engine.cfg.Now = func() time.Time { return s.Runtime.ExecutedAt.Add(35 * time.Minute) }
	r.tick(t)
	id := r.judge(t, p.ID, verify.OutcomeImproved)
	_, err := r.pool.Exec(t.Context(), `ALTER INDEX public.idx_plan_a RENAME TO idx_plan_a_orig;
      CREATE INDEX idx_plan_a ON public.orders (id)`)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		r.tick(t)
	}
	got := mustGet(t, r.store, p.ID)
	step := got.Steps[0].Runtime
	if got.Status != StatusHalted || step.State != StateFailed || step.Verdict != OutcomeRegressed ||
		step.ActionLogID == nil || *step.ActionLogID != id || got.Steps[1].Runtime.QueueID != nil ||
		!r.indexValid(t, "idx_plan_a_orig") || !r.indexValid(t, "idx_plan_a") ||
		r.indexValid(t, "idx_plan_b") || r.actionOutcome(t, id) == "rolled_back" {
		t.Fatalf("unexpected recovery plan=%s states=%v verdict=%s", got.Status, states(got),
			step.Verdict)
	}
	assertRecoveryPage(t, recorder.sent(), "orders", p.ID, id)
}

func assertRecoveryPage(t *testing.T, events []notify.Event, db string, plan, action int64) {
	t.Helper()
	if len(events) != 1 {
		t.Fatalf("expected one recovery alert, got %d", len(events))
	}
	e := events[0]
	t.Logf("plan=%d action=%d type=%s severity=%s class=%s neverMuted=%t",
		plan, action, e.Type, e.Severity, notify.ClassOf(e), notify.NeverMuted(e))
	if notify.ClassOf(e) != notify.ClassPage || !notify.NeverMuted(e) ||
		e.Data["database"] != db || e.Data["plan_id"] != plan || e.DedupKey == "" ||
		!strings.Contains(e.Body, fmt.Sprint(action)) ||
		!strings.Contains(strings.ToLower(e.Body), "rollback") {
		t.Errorf("recovery must be an unmutable, scoped page identifying the action")
	}
	if strings.Contains(e.Body, "PRIVATE_TEST_DETAIL") ||
		strings.Contains(e.Subject, "PRIVATE_TEST_DETAIL") {
		t.Errorf("nonpublic failure text in outbound recovery notice")
	}
	if _, ok := notify.PlanCardOf(e); ok {
		t.Error("a failed recovery is not an approval card")
	}
}

// Ensure failure survives a handoff between worker ticks, even when the failing
// action previously improved and a later step triggered the checkpoint walk.
func TestRecoveryAlertFailedCheckpointStep(t *testing.T) {
	f := newEngineFixture(t, "recovery_alert_checkpoint")
	p := f.approved(walkChain(3, 3, 0))
	f.exec.rollbackFailSQL = map[string]error{
		p.Steps[1].ProposedSQL: errors.New("PRIVATE_TEST_DETAIL"),
	}
	got := f.runVerdicts(p.ID, map[int]string{3: "regressed"}, 25)
	st := got.Steps[1].Runtime
	if got.Status != StatusHalted || st.State != StateFailed || st.ActionLogID == nil ||
		st.Verdict != OutcomeImproved || got.Steps[2].Runtime.State != StateReverted {
		t.Fatalf("checkpoint did not fail as expected: %v %v", got.Status, states(got))
	}
	check := f.newEngine("replacement", f.leader)
	var wg sync.WaitGroup
	for _, engine := range []*Engine{f.engine, check} {
		wg.Go(func() {
			if err := engine.Tick(t.Context()); err != nil {
				t.Errorf("tick: %v", err)
			}
		})
	}
	wg.Wait()
	assertRecoveryPage(t, f.notes.sent(), "db1", p.ID, *st.ActionLogID)
}

func TestRecoveryAlertOnlyFailedReversalsPage(t *testing.T) {
	for _, cause := range []string{"execution", "reverted", "missing_evidence"} {
		t.Run(cause, func(t *testing.T) {
			f := newEngineFixture(t, "recovery_alert_ordinary")
			p := f.approved(chain(1, 101))
			verdict := "regressed"
			if cause == "execution" {
				f.manual.refuse[p.Steps[0].ProposedSQL] = "rollback failed"
			}
			if cause == "missing_evidence" {
				verdict = "insufficient_evidence"
			}
			got := f.runUntil(p.ID, verdict, 15)
			want := map[string]StepState{"execution": StateFailed, "reverted": StateReverted,
				"missing_evidence": StateHalted}[cause]
			if got.Status != StatusHalted || got.Steps[0].Runtime.State != want {
				t.Fatalf("%s got %v %v", cause, got.Status, states(got))
			}
			events := f.notes.sent()
			if len(events) != 1 || notify.ClassOf(events[0]) != notify.ClassAsk ||
				notify.NeverMuted(events[0]) {
				t.Fatalf("ordinary halt should ask once, event count=%d", len(events))
			}
		})
	}
}
