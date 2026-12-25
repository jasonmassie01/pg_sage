package specialist

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/decide"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/mcptoken"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func proposerContext() context.Context {
	ctx := agentguard.WithIdentity(context.Background(), *proposer.agent)
	return policy.WithPrincipalRef(ctx, policy.PrincipalRef{ID: proposer.PrincipalID,
		SponsorID: *proposer.agent.Principal.SponsorUserID, Tool: "specialist_request_remediation"})
}

func TestAuthorityRejectsIncompleteAgent(t *testing.T) {
	h := remediationHarness(t)
	ctx := context.Background()
	id := *proposer.agent
	id.TokenID = "different"
	for _, bad := range []context.Context{ctx, agentguard.WithIdentity(ctx, *proposer.agent),
		policy.WithPrincipalRef(ctx, policy.PrincipalRef{ID: proposer.PrincipalID}),
		policy.WithPrincipalRef(proposerContext(), policy.PrincipalRef{ID: "someone_else"}),
		agentguard.WithIdentity(proposerContext(), id)} {
		_, err := h.svc.RequestRemediation(bad, proposer, "orders", string(inv), cancelID,
			RemediationRequest{})
		require.True(t, errors.Is(err, ErrScope), "want scope refusal, got %v", err)
	}
	require.Empty(t, h.orders.requested)
	require.Empty(t, h.orders.submitted)
}

type gatedBackend struct {
	*fakeBackend
	gate  policy.Gate
	ref   policy.PrincipalRef
	id    agentguard.Identity
	calls int
}

func (b *gatedBackend) SubmitCustodian(ctx context.Context, _ sre.Investigation,
	p sre.ActionProposal, _ string) (GateOutcome, error) {
	b.id, _ = agentguard.IdentityFromContext(ctx)
	b.ref, _ = policy.PrincipalRefFromContext(ctx)
	b.calls++
	d := b.gate.Authorize(ctx, policy.ActionRequest{Feature: "index",
		SQL: p.SQL, TargetObjs: p.Targets,
		Contract: &policy.ActionContract{ActionType: "create_index", RiskTier: policy.RiskSafe,
			RollbackClass: policy.RollbackReversible}})
	decision := string(d.Verdict)
	if d.Verdict == policy.VerdictQueueApproval {
		decision = executor.PolicyDecisionQueueApproval
	}
	return GateOutcome{Decision: decision, Reason: string(d.Reason)}, nil
}

func authorityGate(principals *agentguard.Store) policy.Gate {
	doc := policy.StaffedProfile()
	doc.MaintenanceWindows = []string{"always"}
	return policy.NewGate(policy.GateConfig{
		Runtime: func(context.Context, policy.ActionRequest) (policy.RuntimeState, error) {
			return policy.RuntimeState{ExecutorEnabled: true, TrustLevel: policy.TrustAutonomous,
				ExecutionMode: policy.ExecutionAuto, Tier3Safe: true, Tier3Moderate: true,
				InConfiguredWindow: true, RampStart: time.Now().Add(-90 * 24 * time.Hour)}, nil
		},
		ValidateSQL: func(string) error { return nil },
		Policy: func(context.Context, policy.ActionRequest) (policy.Document, error) {
			return doc, nil
		},
		Agents: decide.New(decide.Config{Principals: principals}).Policy("orders"),
	})
}

// AT-AUTH-2. A real agent token, live principal lookup, service and standing gate.
// No target SQL is executed. The known candidate takes the place of the advisor.
func TestAuthorityAgentTransportToGate(t *testing.T) {
	pool := livePool(t)
	ctx := context.Background()
	tokens := mcptoken.NewStore(pool)
	principal := livePrincipal(t, pool, "gate")
	tok, err := tokens.Create(ctx, mcptoken.CreateRequest{
		Kind: mcptoken.KindAgent, Name: uniqueToken("gate"), Scopes: []string{"read", "propose"},
		Databases: []string{"orders"}, ExpiresIn: time.Hour, CreatedBy: "admin", PrincipalID: principal})
	require.NoError(t, err)
	h := remediationHarness(t)
	b := &gatedBackend{fakeBackend: h.orders, gate: authorityGate(agentguard.NewStore(pool))}
	h.svc.dir = fakeDirectory{"orders": b}
	handler := NewHandler(h.svc, NewTokenAuthenticator(tokens), HandlerOptions{})
	path := base + "/databases/orders/investigations/" + string(inv)
	rem := path + "/remediations/" + custodianID(t, h, "freeze") + "/request"
	post := func(status int) RemediationResponse {
		w := call(t, handler, "POST", rem, tok.Secret, "")
		require.Equal(t, status, w.Code, w.Body.String())
		var resp RemediationResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp
	}
	set := func(status, env string) {
		_, err := pool.Exec(ctx, `UPDATE sage.guard_principals SET status=$2,env_ceiling=$3 WHERE id=$1`,
			principal, status, env)
		require.NoError(t, err)
	}
	require.Equal(t, "queued_for_approval", post(200).Verdict, "unsponsored L2 proposal")
	require.Equal(t, principal, b.ref.ID)
	require.Equal(t, tok.ID, b.id.TokenID)
	require.Equal(t, "specialist_request_remediation", b.ref.Tool)
	require.False(t, b.id.Principal.Sponsored())
	set("active", "dev")
	require.Equal(t, string(decide.ReasonEnvCeiling), post(200).Reason)
	set("frozen", "dev")
	require.Equal(t, 200, call(t, handler, "GET", path, tok.Secret, "").Code)
	post(403)
	set("retired", "dev")
	post(401)
	require.Equal(t, 401, call(t, handler, "GET", path, tok.Secret, "").Code)
	require.Equal(t, 2, b.calls)
}
