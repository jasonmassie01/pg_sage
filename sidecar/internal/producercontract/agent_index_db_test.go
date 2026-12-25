//go:build integration && cgo

package producercontract

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentask"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

// This gate supplies only the caller's decision, never the SQL or the receipt.
// A later human approval passes through the real executor and current database.
type agentReview struct{ policy.Gate }

func (agentReview) Authorize(_ context.Context, r policy.ActionRequest) policy.Decision {
	if r.Contract != nil && r.Contract.ActionType == "create_index_concurrently" &&
		len(r.TargetObjs) == 1 && r.TargetObjs[0] == "public.order_items" {
		return policy.Decision{Verdict: policy.VerdictQueueApproval}
	}
	return policy.Decision{Verdict: policy.VerdictBlocked}
}

func TestProducerAgentIdeaNeedsHumanAndRecordsExactlyOneBuild(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	s := agentask.Submission{Ask: agentask.Ask{Kind: "add_index",
		DDL: "CREATE INDEX ON public.order_items (parent_id)"}, Gate: agentReview{},
		Actor: "mcp:fixture", Name: "Fixture", Database: db.Config().ConnConfig.Database,
		Pool: db, Reason: "Check the foreign key"}
	a, err := agentask.Submit(ctx, s)
	if err != nil || a.Verdict != "ask" || a.State != "waiting" {
		t.Fatal(a, err)
	}
	qid, err := strconv.Atoi(strings.TrimPrefix(a.Handle, "change_approval:"))
	if err != nil || qid < 1 {
		t.Fatal(a.Handle)
	}
	checkNoIndex(t, db)
	proposal := agentask.Index{Schema: "public", Table: "order_items", Columns: []string{"parent_id"}}.Render()
	proof.Check(t, proposal.Kind, proposal.SQL, proposal.Undo)
	queue := store.NewActionStore(db)
	if _, err = queue.ApproveExpecting(ctx, qid, 1, proposal.SQL+"x"); err == nil {
		t.Fatal("different SQL approved")
	}
	row, err := queue.ApproveExpecting(ctx, qid, 1, proposal.SQL)
	if err != nil || row == nil || row.RollbackSQL != proposal.Undo {
		t.Fatal(row, err)
	}
	result, err := e.RunApprovedAction(ctx, *row, 1)
	if err != nil || result.ActionLogID == 0 {
		t.Fatal(result, err)
	}
	if err = queue.MarkExecuted(ctx, qid, result.ActionLogID, "monitoring"); err != nil {
		t.Fatal(err)
	}
	var valid, closed bool
	err = db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_index
 WHERE indrelid='order_items'::regclass AND indisvalid AND indkey[0]=1),
 EXISTS(SELECT FROM sage.action_queue q JOIN sage.findings f ON f.id=q.finding_id
 WHERE q.id=$1 AND q.status='executed' AND f.status<>'open' AND q.origin_ref IS NOT NULL)`,
		qid).Scan(&valid, &closed)
	if err != nil || !valid || !closed {
		t.Fatalf("built %t, closed %t: %v", valid, closed, err)
	}
	again, err := agentask.Submit(ctx, s)
	if err != nil || again.Verdict != "tell" || again.Handle != "" {
		t.Fatal(again, err)
	}
}
