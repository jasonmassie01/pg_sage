package mcp

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/specialist"
	"github.com/pg-sage/sidecar/internal/sre"
	sreaction "github.com/pg-sage/sidecar/internal/sre/action"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// AT-AUTH-3. An inaccessible target is indistinguishable from a nonexistent one.
func TestAuthorityUpgradeSecondaryTarget(t *testing.T) {
	b := &upgradeRecordingBackend{}
	s := NewServer(b).WithDirectory(fleetOf("orders", "billing"))
	p := Principal{Actor: "user:7", Role: "viewer", Databases: []string{"orders"}}
	ctx := WithPrincipal(context.Background(), p)
	for _, target := range []string{"billing", "unknown"} {
		for _, brief := range []bool{true, false} {
			args := fmt.Sprintf(`{"database":"orders","target_major":18,"brief":%t,`+
				`"target_database":%q}`, brief, target)
			resp := invoke(t, s, ctx, toolCall("upgrade_readiness", args))
			require.Equal(t, codeNotPermitted, resp.Error.Code)
		}
	}
	require.Equal(t, 0, b.calls)
	p.Databases = append(p.Databases, "billing")
	resp := invoke(t, s, WithPrincipal(ctx, p), toolCall("upgrade_readiness",
		`{"database":"orders","target_major":18,"target_database":"billing"}`))
	require.Equal(t, 0, resp.Error.Code)
	require.Equal(t, 1, b.calls)
	require.Equal(t, "billing", b.last.TargetDatabase)
}

// AT-MCP-1 uses the actual queue and HTTP status reader against the same database.
// No existing queue rows or fake ownership fields are used.
func TestAuthorityRealApprovalTracking(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	q := sreaction.NewPGApprovalQueue(pool, nil)
	item := sreaction.ApprovalItem{ProposalID: sre.NewUUID(), InvestigationID: sre.NewUUID(),
		Database: "orders", Actor: "mcp:token:one", PID: 5151,
		SQL: "SELECT pg_cancel_backend(5151)", Title: "cancel",
		BackendStart: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	first := Principal{Kind: KindAgent, PrincipalID: "agp_aaaaaaaaaaaaaaaaaaaa",
		Actor: "token:one", Scopes: []Scope{ScopeRead, ScopePropose}}
	second := Principal{Kind: KindAgent, PrincipalID: "agp_bbbbbbbbbbbbbbbbbbbb",
		Actor: "token:two", Scopes: []Scope{ScopeRead, ScopePropose}}
	unknown := Principal{Kind: KindAgent, PrincipalID: "agp_cccccccccccccccccccc",
		Actor: "token:three", Scopes: []Scope{ScopeRead, ScopePropose}}
	var queueID int
	for _, p := range []Principal{first, second, first} {
		ctx := policy.WithPrincipalRef(WithPrincipal(context.Background(), p),
			policy.PrincipalRef{ID: p.PrincipalID, Tool: "specialist_request_remediation"})
		ctx = sreaction.WithRequester(ctx, ActorFromContext(ctx), "mcp")
		row, err := q.Enqueue(ctx, item)
		require.NoError(t, err)
		if queueID == 0 {
			queueID = row.QueueID
		}
		require.Equal(t, queueID, row.QueueID)
	}
	args := fmt.Sprintf(`{"database":"orders","handle":"change_approval:%d"}`, queueID)
	for _, p := range []Principal{first, second} {
		got, err := httpTool(t, urlFor(p), toolGetRequestStatus, args)
		require.Nil(t, err)
		require.Equal(t, "pending", got["state"])
	}
	_, err := httpTool(t, urlFor(unknown), toolGetRequestStatus, args)
	require.Equal(t, "not_found", err["reason"])
	assertApprovalRequester(t, first, queueID)
	other, readErr := readQueue(WithPrincipal(context.Background(), first), pool,
		int64(queueID), "other")
	require.NoError(t, readErr)
	require.Empty(t, other.OwnerPrincipalID, "same physical database, different logical target")
	require.Empty(t, other.OwnerActor)
}

func assertApprovalRequester(t *testing.T, p Principal, queueID int) {
	t.Helper()
	ctx := WithPrincipal(context.Background(), p)
	out := withHeldFields(ctx, "specialist_request_remediation", []byte(`{"database":"orders"}`),
		toolSuccess(specialist.RemediationResponse{Verdict: "queued_for_approval",
			ApprovalQueueID: queueID}))
	content := objectMap(t, out["structuredContent"])
	require.Equal(t, fmt.Sprintf("change_approval:%d", queueID), content["handle"])
	require.Equal(t, toolGetRequestStatus, objectMap(t, content["status"])["tool"])
	require.Equal(t, toolWaitForDecision, objectMap(t, content["wait"])["tool"])
}

func TestAuthorityOperatorReceiptBoundToToken(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	p := Principal{Kind: KindHuman, Role: "operator", Actor: "token:one"}
	ctx := WithPrincipal(context.Background(), p)
	ctx = sreaction.WithRequester(ctx, ActorFromContext(ctx), "mcp")
	item := sreaction.ApprovalItem{ProposalID: sre.NewUUID(), InvestigationID: sre.NewUUID(),
		Database: "orders", Actor: "token:specialist:one", PID: 5152,
		SQL: "SELECT pg_cancel_backend(5152)", Title: "cancel",
		BackendStart: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	row, err := sreaction.NewPGApprovalQueue(pool, nil).Enqueue(ctx, item)
	require.NoError(t, err)
	args := fmt.Sprintf(`{"database":"orders","handle":"change_approval:%d"}`, row.QueueID)
	got, toolErr := httpTool(t, urlFor(p), toolGetRequestStatus, args)
	require.Nil(t, toolErr)
	require.Equal(t, "pending", got["state"])
	other := WithPrincipal(context.Background(), Principal{Kind: KindHuman, Actor: "token:two",
		Role: "operator"})
	rec, err := readQueue(other, pool, int64(row.QueueID), "orders")
	require.NoError(t, err)
	require.False(t, ownsRequest(other, rec))
	out := withHeldFields(ctx, "specialist_request_remediation", []byte(`{"database":"orders"}`),
		toolSuccess(specialist.RemediationResponse{Verdict: "already_requested",
			RequestedBy: item.Actor, ApprovalQueueID: row.QueueID}))
	content := objectMap(t, out["structuredContent"])
	require.Equal(t, toolGetRequestStatus, objectMap(t, content["status"])["tool"])
	require.Equal(t, toolWaitForDecision, objectMap(t, content["wait"])["tool"])
}
