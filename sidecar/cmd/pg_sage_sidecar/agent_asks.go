package main

import (
	"context"
	"strings"

	"github.com/pg-sage/sidecar/internal/agentask"
	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/mcp"
)

func handleAgentAsk(ctx context.Context, in agentask.Submission) (agentask.Answer, error) {
	inst := mcpInstanceFor(ctx, fleetMgr, in.DatabaseID)
	if inst == nil || inst != fleetMgr.GetInstance(in.Database) || inst.Pool == nil {
		return agentask.Answer{}, mcp.ErrIntentUnavailable
	}
	in.Pool = inst.Pool
	in.Gate = mcp.NeverApproved(&fleetStandingPolicyGate{manager: fleetMgr})
	in.Existing = func(ctx context.Context, a agentask.Ask) (agentask.Proposal, error) {
		return api.ResolveAgentFix(ctx, fleetMgr, in.Database, a)
	}
	if in.Name == "" {
		in.Name = "An agent"
	}
	answer, err := agentask.Submit(ctx, in)
	if err == nil && answer.State == "waiting" {
		control := governanceControlPool(cfg, fleetMgr, globalMetaState)
		if control != nil {
			page, id := "home", ""
			if number, found := strings.CutPrefix(answer.Handle, "change_approval:"); found {
				page, id = "changes", number
			}
			answer.DecideURL = sharedNotifyDispatcher(control).Link(page, id, in.Database)
		}
	}
	return answer, err
}

func readAgentHome(ctx context.Context, r mcp.CoreRead) (any, error) {
	if r.Operation == "get_checkup" {
		return api.CurrentCheckup(ctx, fleetMgr, cfg, checkupControl(r.Database), r.Database)
	}
	return api.MCPCoreReader(fleetMgr)(ctx, r)
}
