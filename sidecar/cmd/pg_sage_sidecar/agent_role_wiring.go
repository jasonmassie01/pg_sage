package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// Resolve the physical DB under the same lifecycle fence used by stop release.
// A fleet alias is not necessarily the database name accepted by GRANT CONNECT.
func roleSetup(p WireParams) api.AgentRoleService {
	return func(ctx context.Context, r api.AgentRoleInput) (api.AgentRoleReply, error) {
		var out api.AgentRoleReply
		if p.FleetMgr == nil || p.Cfg == nil {
			return out, agentguard.ErrUnavailable
		}
		err := p.FleetMgr.WithLifecycle(ctx, func(*fleet.LifecycleMutation) error {
			return prepareAgentRole(ctx, p, r, &out)
		})
		return out, err
	}
}

func prepareAgentRole(ctx context.Context, p WireParams, r api.AgentRoleInput,
	out *api.AgentRoleReply) error {
	control := controlPoolOf(p.Cfg, p.FleetMgr, p.MetaState)
	inst := p.FleetMgr.GetInstance(r.Database)
	if control == nil || inst == nil || inst.Pool == nil || inst.Executor == nil {
		return agentguard.ErrUnavailable
	}
	store := agentguard.NewStore(control)
	person, err := store.Get(ctx, r.Principal)
	if err != nil {
		return err
	}
	if person.Status != agentguard.StatusActive || !person.Sponsored() {
		return agentguard.ErrApprovalRequired
	}
	freezes := agentFreezes(control)
	if freezes == nil {
		return agentguard.ErrUnavailable
	}
	stopped, _, err := freezes.Frozen(ctx, r.Principal, r.Database)
	if err != nil || stopped {
		return agentguard.ErrUnavailable
	}
	cluster := clusterKeyOf(ctx, r.Database, inst.Pool)
	if cluster == "" {
		return agentguard.ErrUnavailable
	}
	err = inspectLogin(ctx, r, inst, person, cluster, out)
	if err != nil || r.Decision == "review" {
		return err
	}
	if !out.Ready || out.Revision != r.Revision {
		return api.ErrRoleChanged
	}
	kr, err := configSecretKeyring(ctx, control)
	if err != nil || kr == nil {
		return agentguard.ErrEncryptionKeyRequired
	}
	manager, err := agentguard.NewRoleManager(store, kr, agentRoleConfig(p.Cfg))
	if err != nil {
		return err
	}
	return ensureLogin(ctx, manager, r, inst, cluster, out)
}

func inspectLogin(ctx context.Context, r api.AgentRoleInput, inst *fleet.DatabaseInstance,
	p agentguard.Principal, cluster string, out *api.AgentRoleReply) error {
	out.Principal, out.Database = r.Principal, r.Database
	var oid uint32
	var version int
	err := inst.Pool.QueryRow(ctx, `/* pg_sage */ SELECT datname, oid,
		current_setting('server_version_num')::int FROM pg_catalog.pg_database
		WHERE datname=current_database()`).Scan(&out.Target, &oid, &version)
	if err != nil {
		return agentguard.ErrUnavailable
	}
	self, err := agentguard.SelfCheck(ctx, inst.Pool)
	if err != nil {
		return agentguard.ErrUnavailable
	}
	out.Problems = self.Problems()
	if version < agentguard.MinRoleServerVersion {
		out.Problems = append(out.Problems, "Managed login setup requires PostgreSQL 16 or later.")
	}
	out.Ready = len(out.Problems) == 0
	b, err := json.Marshal([]any{p.ID, p.UpdatedAt, r.Reviewer, r.Database, inst.RegistrationKey(),
		cluster, oid, out.Target, version, self.Role})
	if err != nil {
		return agentguard.ErrUnavailable
	}
	hash := sha256.Sum256(b)
	out.Revision = hex.EncodeToString(hash[:])
	return nil
}

func ensureLogin(ctx context.Context, manager *agentguard.RoleManager, r api.AgentRoleInput,
	inst *fleet.DatabaseInstance, cluster string, out *api.AgentRoleReply) error {
	req := agentguard.RoleRequest{PrincipalID: r.Principal, Executor: inst.Executor,
		Approval: agentguard.Approval{ApprovedBy: r.Reviewer},
		Cluster: agentguard.Cluster{Key: cluster, Admin: inst.Pool,
			Databases: []agentguard.ClusterDatabase{{Name: out.Target, Pool: inst.Pool}}}}
	result, err := manager.Ensure(ctx, req)
	if err != nil {
		return err
	}
	if result.ActionID <= 0 {
		return agentguard.ErrUnavailable
	}
	out.Action = strconv.FormatInt(result.ActionID, 10)
	out.Warnings = append(result.SkippedSettings, result.Ownership...)
	return nil
}
