package action

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func requesterContext(ctx context.Context, id string) context.Context {
	ctx = policy.WithPrincipalRef(ctx, policy.PrincipalRef{ID: id,
		Tool: "specialist_request_remediation"})
	return WithRequester(ctx, "mcp:token:"+id, "mcp")
}

// A second authorized requester gains a receipt only. The initiating principal stays
// on the queue, so a different caller cannot replace the identity used at execution.
func TestAuthorityDeduplicatedRequesters(t *testing.T) {
	h := newActionHarness(t, nil)
	p, err := h.actions.Propose(h.ctx, h.inv.ID, "user:1")
	require.NoError(t, err)
	first, err := h.actions.RequestExecution(requesterContext(h.ctx, "first"), p.ID, "first")
	require.NoError(t, err)
	var wg sync.WaitGroup
	for _, id := range []string{"first", "second", "second", "third"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := h.actions.RequestExecution(requesterContext(h.ctx, id), p.ID, id)
			if err != nil || got.QueueID != first.QueueID {
				t.Errorf("duplicate request %s: %v", id, err)
			}
		}()
	}
	wg.Wait()
	var principal, actor, via string
	var count int
	err = h.pool.QueryRow(h.ctx, `SELECT q.principal_id,q.proposed_by,q.proposed_via,count(*)
 FROM sage.action_queue q JOIN sage.queue_requester r ON r.queue_id=q.id
 WHERE q.id=$1 AND r.transport='mcp' AND r.database_name='orders'
 AND r.proposal_id=$2 AND r.investigation_id=$3 GROUP BY q.id`,
		first.QueueID, string(p.ID), string(h.inv.ID)).Scan(&principal, &actor, &via, &count)
	require.NoError(t, err)
	require.Equal(t, "first", principal)
	require.Equal(t, "mcp:token:first", actor)
	require.Equal(t, "agent", via)
	require.Equal(t, 3, count)
	require.Equal(t, 1, h.queueRows(t, p.ID))
	approved := h.approved(t, first, 17)
	require.Equal(t, "first", approved.PrincipalID)
}

func TestAuthorityQueueMissingOwnerAndWrongTarget(t *testing.T) {
	_, pool, ctx := liveStore(t, sre.DefaultLimits())
	q := NewPGApprovalQueue(pool, nil)
	item := approvalItem(sre.NewUUID())
	item.Actor = ""
	_, err := q.Enqueue(ctx, item)
	require.True(t, errors.Is(err, sre.ErrInvalidRequest))
	item.Actor = "user:1"
	orig, err := q.Enqueue(ctx, item)
	require.NoError(t, err)
	require.True(t, orig.Created)
	item.Database = "forbidden"
	_, err = q.Enqueue(requesterContext(ctx, "foreign"), item)
	require.True(t, errors.Is(err, sre.ErrInvalidRequest))
	var n int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM sage.queue_requester WHERE queue_id=$1`,
		orig.QueueID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}
