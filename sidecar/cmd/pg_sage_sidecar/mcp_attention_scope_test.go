package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The two databases have identical local IDs. Hide the second database
// from the agent, then break its source without changing the agent's view.
func TestMCPHandoffAttentionFreshScopeAndCallerSwitch(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	p := attentionFixture(t, mgr, "west", 44)
	q := attentionFixture(t, mgr, "east", 45)
	s := handoffPublicServer(t, mgr)
	agent := attentionReadAgent(t, []string{"west"})
	person := mcp.WithPrincipal(t.Context(), mcp.Principal{Actor: "user:12", Role: "operator"})
	args := map[string]any{"attention": true, "kinds": []string{"advice"}}
	both := handoffRead(t, s, person, "get_inbox", args, false)
	require.Equal(t, float64(4), both["total"])
	require.Equal(t, false, both["lower_bound"])
	checkAttentionPair(t, handoffRead(t, s, agent, "get_inbox", args, false), "west")
	_, err := q.Exec(t.Context(), `ALTER TABLE sage.review_investigation RENAME TO hidden_review`)
	require.NoError(t, err)
	limited := handoffRead(t, s, agent, "get_inbox", args, false)
	checkAttentionPair(t, limited, "west")
	require.NotContains(t, fmt.Sprint(limited), "east")
	global := handoffRead(t, s, person, "get_inbox", args, false)
	require.Equal(t, float64(3), global["total"])
	require.Equal(t, true, global["lower_bound"])
	problems := global["errors"].([]any)
	require.Len(t, problems, 1)
	require.Equal(t, "east", problems[0].(map[string]any)["database"])
	require.Contains(t, fmt.Sprint(problems), "could not check Senior DBA investigations")
	args["database"] = "east"
	refusal := handoffRead(t, s, agent, "get_inbox", args, true)
	require.Equal(t, "database_not_permitted", refusal["error"].(map[string]any)["reason"])
	args["database"] = "west"
	checkAttentionPair(t, handoffRead(t, s, person, "get_inbox", args, false), "west")
	assertAttentionUntouched(t, p)
	_, err = q.Exec(t.Context(), `ALTER TABLE sage.hidden_review RENAME TO review_investigation`)
	require.NoError(t, err)
	assertAttentionUntouched(t, q)
}

type attentionCensusProbe struct {
	calls atomic.Int32
	fail  bool
}

func (c *attentionCensusProbe) CensusProposals(context.Context) ([]fleet.CensusProposal, error) {
	c.calls.Add(1)
	if c.fail {
		return nil, context.DeadlineExceeded
	}
	return []fleet.CensusProposal{
		{DatabaseKey: "north", Proposal: "idle", Owner: "PRIVATE_OWNER", Creator: "PRIVATE_CREATOR"},
		{DatabaseKey: "unmanaged", Proposal: "PRIVATE_UNMANAGED"},
		{DatabaseKey: "hidden", Proposal: "PRIVATE_UNAUTHORIZED"},
	}, nil
}

func TestMCPHandoffAttentionFreshEmptyGrantSkipsFleetReads(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "hidden", DatabaseID: 47,
		Status: &fleet.InstanceStatus{Connected: false}})
	c := &attentionCensusProbe{fail: true}
	mgr.SetCensus(c)
	s := handoffPublicServer(t, mgr)
	args := map[string]any{"attention": true, "kinds": []string{"advice"}}
	for _, allowed := range [][]string{{}, {"removed"}} {
		got := handoffRead(t, s, attentionReadAgent(t, allowed), "get_inbox", args, false)
		require.Equal(t, float64(0), got["total"])
		require.Equal(t, int32(0), c.calls.Load())
		require.Equal(t, false, got["lower_bound"])
		require.Len(t, got["errors"].([]any), 0)
	}
	p := mcp.Principal{Actor: "user:9", Role: "viewer", DatabasesUnavailable: true}
	unavailable := mcp.WithPrincipal(t.Context(), p)
	got := handoffRead(t, s, unavailable, "get_inbox", args, true)
	require.Equal(t, "unavailable", got["error"].(map[string]any)["reason"])
	require.Equal(t, int32(0), c.calls.Load())
}

func TestMCPHandoffAttentionFreshCensusIsMonitoredOnly(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	p := attentionFixture(t, mgr, "north", 46)
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "hidden", DatabaseID: 47,
		Status: &fleet.InstanceStatus{Connected: false}})
	c := &attentionCensusProbe{}
	mgr.SetCensus(c)
	s := handoffPublicServer(t, mgr)
	args := map[string]any{"attention": true, "kinds": []string{"advice"}}
	got := handoffRead(t, s, attentionReadAgent(t, []string{"north"}), "get_inbox", args, false)
	require.Equal(t, float64(3), got["total"])
	require.Equal(t, false, got["lower_bound"])
	require.Equal(t, int32(1), c.calls.Load())
	require.Contains(t, fmt.Sprint(got), "sage.sprawl_census")
	require.NotContains(t, fmt.Sprint(got), "hidden")
	require.NotContains(t, fmt.Sprint(got), "unmanaged")
	assertAttentionUntouched(t, p)
}

func TestMCPHandoffAttentionFreshDisconnectedAllowedDatabase(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	for id, name := range []string{"audit", "external"} {
		mgr.RegisterInstance(&fleet.DatabaseInstance{Name: name, DatabaseID: 51 + id,
			Status: &fleet.InstanceStatus{Connected: false}})
	}
	s := handoffPublicServer(t, mgr)
	args := map[string]any{"attention": true, "kinds": []string{"advice"}}
	ctx := attentionReadAgent(t, []string{"audit", "removed"})
	got := handoffRead(t, s, ctx, "get_inbox", args, false)
	require.Equal(t, float64(0), got["total"])
	require.Equal(t, true, got["lower_bound"])
	problems := got["errors"].([]any)
	require.Len(t, problems, 2)
	for _, problem := range problems {
		require.Equal(t, "audit", problem.(map[string]any)["database"])
		require.Equal(t, "advice", problem.(map[string]any)["source"])
		require.Equal(t, "not connected", problem.(map[string]any)["error"])
	}
	require.NotContains(t, fmt.Sprint(got), "external")
}

func TestMCPHandoffAttentionFreshWhyNotMissingEvidence(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	p := attentionFixture(t, mgr, "south", 48)
	_, err := p.Exec(t.Context(), `ALTER TABLE sage.findings RENAME TO hidden_findings`)
	require.NoError(t, err)
	s := handoffPublicServer(t, mgr)
	ctx := attentionReadAgent(t, []string{"south"})
	got := handoffRead(t, s, ctx, "why_not", map[string]any{
		"database": "south", "finding_id": 171}, false)
	require.Equal(t, "south", got["database"])
	require.Equal(t, "171", got["finding_id"])
	links := got["links"].([]any)
	require.Len(t, links, 10)
	for i, name := range []string{"finding", "candidate"} {
		step := links[i+1].(map[string]any)
		require.Equal(t, name, step["name"])
		require.Equal(t, "unknown", step["status"])
		require.Equal(t, "sqlstate_42P01", step["error"])
		require.Nil(t, step["fix"])
	}
	require.Equal(t, "emergency_stop", links[9].(map[string]any)["name"])
	require.NotContains(t, fmt.Sprint(got), "sage.findings")
	assertAttentionUntouched(t, p)
}
