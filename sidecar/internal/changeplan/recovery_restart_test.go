package changeplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/verify"
)

// A previous worker or the general verifier already attempted rollback.
// The real action log and DBVerdicts are authoritative even when no workload
// measurement is in yet, or a previously recorded measurement looked healthy.
func TestRecoveryRestartDoesNotRetryRecordedFailure(t *testing.T) {
	for _, mode := range []string{"restart", "pending", "improved", "regressed"} {
		t.Run(mode, func(t *testing.T) {
			f := newEngineFixture(t, "recovery_restart")
			p := f.approved(chain(2, 101))
			f.tick()
			f.tick()
			s := f.get(p.ID).Steps[0]
			if s.Runtime.State != StateJudging || s.Runtime.ActionLogID == nil {
				t.Fatalf("first step %s, missing a judging action", s.Runtime.State)
			}
			action := seedRecordedFailure(t, f, s, mode)
			f.engine.cfg.Verdicts = NewDBVerdicts(f.pool)
			for range 6 {
				f.tick()
			}
			got := f.get(p.ID)
			step := got.Steps[0].Runtime
			var outcome string
			err := f.pool.QueryRow(f.ctx, `SELECT outcome FROM sage.action_log
				WHERE id=$1`, action).Scan(&outcome)
			if err != nil || f.exec.rollbackCount() != 0 || outcome != "rollback_failed" ||
				got.Status != StatusHalted || step.State != StateFailed || step.Verdict == "" ||
				got.Steps[1].Runtime.QueueID != nil || countKind(f.events(p.ID), EventHalted) != 1 {
				t.Fatalf("plan=%s state=%s outcome=%s retries=%d err=%v", got.Status,
					step.State, outcome, f.exec.rollbackCount(), err)
			}
			assertRecoveryPage(t, f.notes.sent(), "db1", p.ID, action)
			_, err = f.store.Approve(f.ctx, p.ID, p.PlanHash, 7)
			if !errors.Is(err, ErrNotApprovable) {
				t.Fatalf("approval of failed recovery must be refused, got %v", err)
			}
		})
	}
}

func seedRecordedFailure(t *testing.T, f *engineFixture, s Step, mode string) int64 {
	t.Helper()
	action := *s.Runtime.ActionLogID
	_, err := f.pool.Exec(f.ctx, `UPDATE sage.action_log
		SET outcome='rollback_failed', rollback_reason='PRIVATE_TEST_DETAIL'
		WHERE id=$1`, action)
	if err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "restart":
		_, err = f.pool.Exec(f.ctx, `UPDATE sage.plan_step SET state='reverting',
			claimed_by=NULL, verdict='regressed', verdict_at=now() WHERE id=$1`, s.ID)
	case "improved", "regressed":
		out := verify.Outcome{ActionLogID: action, Verdict: mode, Reason: "prior measurement"}
		err = verify.NewOutcomeStore(f.pool).RecordVerdict(f.ctx, out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return action
}

type failedRecoveryDispatcher struct {
	events chan notify.Event
}

func (d failedRecoveryDispatcher) Dispatch(_ context.Context, evt notify.Event) error {
	d.events <- evt
	return errors.New("fixture dispatcher offline")
}

func TestRecoveryRestartInboxSurvivesUnavailableDispatcher(t *testing.T) {
	for _, mode := range []string{"disabled", "failed"} {
		t.Run(mode, func(t *testing.T) {
			f := newEngineFixture(t, "recovery_offline")
			p := f.approved(chain(1, 101))
			f.tick()
			f.tick()
			action := seedRecordedFailure(t, f, f.get(p.ID).Steps[0], "pending")
			events := make(chan notify.Event, 6)
			f.engine.cfg.Notify = nil
			if mode == "failed" {
				f.engine.cfg.Notify = failedRecoveryDispatcher{events}
			}
			f.engine.cfg.Verdicts = NewDBVerdicts(f.pool)
			for range 6 {
				f.tick()
			}
			items, err := f.store.ListNeedingPerson(t.Context())
			if err != nil || len(items) != 1 || items[0].Recovery == nil ||
				items[0].Recovery.State != StateFailed || items[0].Status != StatusHalted ||
				items[0].Recovery.ActionID != strconv.FormatInt(action, 10) ||
				items[0].Recovery.Verdict != OutcomeUnverifiable ||
				f.exec.rollbackCount() != 0 || countKind(f.events(p.ID), EventHalted) != 1 {
				t.Fatalf("failed recovery must survive offline, items=%d err=%v", len(items), err)
			}
			if mode == "failed" {
				if len(events) != 1 {
					t.Fatalf("dispatch attempts=%d, want one", len(events))
				}
				payload, err := json.Marshal(<-events)
				if err != nil || bytes.Contains(payload, []byte("PRIVATE_TEST_DETAIL")) ||
					bytes.Contains(payload, []byte(p.Steps[0].ProposedSQL)) {
					t.Errorf("recovery event must contain only safe identifiers and guidance")
				}
			}
		})
	}
}
