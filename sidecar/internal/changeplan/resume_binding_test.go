package changeplan

import (
	"strings"
	"testing"
)

// The runner has acknowledged the queue and crashed, but the only ledger
// row with this SQL belongs to a different finding, or no finding at all.
// Neither ambiguity may produce a verdict, an automatic retry or a rollback.
func TestResumeRefusesSameSQLFromAnotherFinding(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   *int64
	}{
		{"different", ptr(int64(11))}, {"absent", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEngineFixture(t, "resume_binding_"+tc.name)
			p := f.approved(chain(3, 101))
			f.killDuringStep2(p, "before")
			s := f.stepAt(p.ID, 2)
			f.exec1(`INSERT INTO sage.action_log(action_type,finding_id,sql_executed,outcome)
    VALUES('create_index',$1,$2,'success')`, tc.id, s.ProposedSQL)
			b := f.restart()
			f.tickWith(b)
			f.tickWith(b)
			rt := f.stepAt(p.ID, 2).Runtime
			items := f.queueItems(p.ID)
			if rt.State != StateHalted || rt.ActionLogID != nil || len(items) != 2 ||
				items[1].ActionLogID != nil || !strings.Contains(rt.StateReason, "finding") ||
				f.manual.callCount() != 1 || f.ledgerRuns(s.ProposedSQL) != 1 {
				t.Fatalf("unrelated ledger attached after restart: step %+v items %+v", rt, items)
			}
			f.checkHalt(p.ID, true)
		})
	}
}

func TestResumePackActionRequiresOriginalFindingEvenIfQueueChanges(t *testing.T) {
	for _, stage := range []string{"before", "after"} {
		t.Run(stage, func(t *testing.T) {
			f := newEngineFixture(t, "resume_pack_"+stage)
			p := createPackBridge(t, f.store, "db1")
			if _, err := f.store.Approve(f.ctx, p.ID, p.PlanHash, 7); err != nil {
				t.Fatal(err)
			}
			f.manual.crash = func(at string) {
				if at == stage {
					panic(errCrash)
				}
			}
			f.crashTick(f.engine)
			rt := f.step1(p.ID)
			if rt.State != StateRunning || rt.QueueID == nil || rt.ActionLogID != nil {
				t.Fatalf("unexpected interruption state: %+v", rt)
			}
			if stage == "before" {
				// Even agreement between the mutable queue row and a stray ledger
				// row cannot replace the finding named in the durable start event.
				f.exec1("UPDATE sage.action_queue SET finding_id=11 WHERE id=$1", *rt.QueueID)
				f.exec1(`INSERT INTO sage.action_log(action_type,finding_id,sql_executed,outcome)
     VALUES('create_index',11,$1,'success')`, p.Steps[0].ProposedSQL)
			}
			f.tickWith(f.restart())
			got := f.step1(p.ID)
			items := f.queueItems(p.ID)
			if len(items) != 1 || f.ledgerRuns(p.Steps[0].ProposedSQL) != 1 {
				t.Fatal("replayed a pack action after restart")
			}
			if stage == "before" {
				f.checkHalt(p.ID, true)
				if got.ActionLogID != nil || items[0].ActionLogID != nil || f.manual.callCount() != 0 {
					t.Fatalf("adopted foreign action %+v", got)
				}
			} else if got.State != StateJudging || got.ActionLogID == nil || items[0].ActionLogID == nil ||
				*got.ActionLogID != *items[0].ActionLogID || f.manual.callCount() != 1 {
				t.Fatalf("lost the recorded pack action: %+v", got)
			}
		})
	}
}
