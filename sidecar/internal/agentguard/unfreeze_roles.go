package agentguard

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
)

// guard_unfreeze on one cluster: restore each role's prior attributes and
// set a new broker password (old passwords fail), in one transaction on
// pg_sage's pool, then store the new sealed credential.

type unfreezeRun struct {
	control pgx.Tx
	attrs   PriorAttrs
	role    ClusterRole
	target  KillTarget
}

// unfreezePlan maps each of the principal's clusters to the configured
// database whose executor runs its unfreeze. A cluster with none fails
// the whole unfreeze before anything changes: its roles stay disabled.
func (s *Switch) unfreezePlan(ctx context.Context, tx pgx.Tx,
	roles []ClusterRole) ([]unfreezeRun, error) {
	if s.keyring == nil {
		return nil, ErrEncryptionKeyRequired
	}
	targets, err := s.targets(ctx)
	if err != nil {
		return nil, fmt.Errorf("agentguard: listing databases to unfreeze on: %w", err)
	}
	byKey := map[string]KillTarget{}
	for _, group := range groupByCluster(targets) {
		for _, t := range group {
			if t.Executor != nil && t.ClusterKey != "" {
				byKey[t.ClusterKey] = t
				break
			}
		}
	}
	var plan []unfreezeRun
	for _, cr := range roles {
		if cr.Status == RoleStatusRetired {
			continue
		}
		t, ok := byKey[cr.ClusterKey]
		if !ok {
			return nil, fmt.Errorf("%w: cluster %s of %s has no configured database with an "+
				"executor; its roles stay disabled", ErrUnavailable, cr.ClusterKey, cr.PrincipalID)
		}
		run := unfreezeRun{role: cr, target: t.forRoles(), control: tx}
		run.attrs, err = run.restoreAttrs(s.cfg.Roles)
		if err != nil {
			return nil, err
		}
		plan = append(plan, run)
	}
	return plan, nil
}

// restoreAttrs is what the roles get back: prior_attrs, else the spec's
// attributes (broker LOGIN, direct lane NOLOGIN in G1).
func (u unfreezeRun) restoreAttrs(rc RoleConfig) (PriorAttrs, error) {
	prior, err := ParsePriorAttrs(u.role.PriorAttrs)
	if err != nil {
		return nil, err
	}
	out := PriorAttrs{
		u.role.BrokerRole: {Login: true, ConnectionLimit: rc.BrokerConnectionLimit},
		u.role.LoginRole:  {Login: false, ConnectionLimit: rc.ConnectionLimit},
	}
	for role := range out {
		if a, ok := prior[role]; ok {
			out[role] = a
		}
	}
	return out, nil
}

// apply runs guard_unfreeze through the cluster's executor, operator
// approved by the admin who completed the sign-off.
func (u unfreezeRun) apply(ctx context.Context, s *Switch, req UnfreezeRequest,
	requestID int64) (UnfreezeCluster, error) {
	contract, ok := executor.PolicyContractFor(executor.ActionTypeGuardUnfreeze)
	if !ok {
		return UnfreezeCluster{}, fmt.Errorf("agentguard: no guard_unfreeze contract")
	}
	args, err := json.Marshal(map[string]any{"principal_id": u.role.PrincipalID,
		"cluster_key": u.role.ClusterKey})
	if err != nil {
		return UnfreezeCluster{}, fmt.Errorf("agentguard: encoding arguments: %w", err)
	}
	gateReq := policy.ActionRequest{Contract: contract, Arguments: args,
		InternalControl: true, OperatorApproved: true,
		Feature:    string(policy.ChangeAgentAccess),
		TargetObjs: []string{"role:" + u.role.LoginRole, "role:" + u.role.BrokerRole},
		Evidence: map[string]any{"source": "agent_governance",
			"principal_id": u.role.PrincipalID, "approved_by": req.ActorUserID,
			"request_id": requestID, "reason": req.Reason}}
	run := &unfreezeExec{u: u, s: s, req: req, requestID: requestID}
	id, err := u.target.Executor.Apply(ctx, executor.ActionIntent{Request: gateReq,
		SlotHeld: true, Execute: run.execute})
	if err != nil && !run.commitAttempted {
		return UnfreezeCluster{}, err
	}
	c := UnfreezeCluster{ClusterKey: u.role.ClusterKey, ActionID: id, Rotated: run.rotated}
	if run.rotated {
		c.Restored = u.attrs
	}
	return c, err
}

type unfreezeExec struct {
	attempt         executor.AgentAttempt
	u               unfreezeRun
	s               *Switch
	req             UnfreezeRequest
	requestID       int64
	statements      []string
	commitAttempted bool
	rotated         bool
}

func (e *unfreezeExec) execute(ctx context.Context,
	decision executor.ActionPolicyDecision) (id int64, result error) {
	shared := e.u.target.Pool == e.s.store.Pool() ||
		(e.req.Session != nil && e.u.target.Pool == e.req.Session.Users)
	lockCtx, release, err := reserveChange(ctx, e.u.target.Pool, shared, true)
	if err != nil {
		return 0, err
	}
	defer release()
	defer e.attempt.Finish(ctx, &id, &result)
	secret, err := newBrokerSecret()
	if err != nil {
		return 0, err
	}
	if err := e.alterRoles(ctx, lockCtx, secret, decision.DecisionID); err != nil {
		return 0, err
	}
	e.rotated = true
	if err := e.recordCredential(ctx, secret); err != nil {
		return 0, err
	}
	return e.record(ctx, decision.DecisionID)
}

// Lock all existing role records under the principal lock. New records must
// also acquire a foreign key lock on that principal. A concurrent retirement
// cannot be overwritten by a plan prepared before taking these locks.
func lockedReleaseRoles(ctx context.Context, tx pgx.Tx, id string) ([]ClusterRole, error) {
	rows, err := tx.Query(ctx, `/* pg_sage guard_unfreeze_roles v1 */
 SELECT `+clusterRoleColumns+` FROM sage.guard_cluster_roles
 WHERE principal_id=$1 ORDER BY cluster_key FOR UPDATE`, id)
	if err != nil {
		return nil, fmt.Errorf("agentguard: locking release roles: %w", err)
	}
	roles, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ClusterRole, error) {
		return scanClusterRole(row)
	})
	if err != nil {
		return nil, fmt.Errorf("agentguard: reading release roles: %w", err)
	}
	return roles, nil
}

// The credential and its release decision belong to the same control
// transaction. Never recreate a missing role or activate a retired one.
func (e *unfreezeExec) recordCredential(ctx context.Context, secret string) error {
	r := e.u.role
	ring := e.s.keyring
	sealed, err := ring.Seal(secret, credentialAAD(r.PrincipalID, r.ClusterKey, r.BrokerRole))
	if err != nil {
		return fmt.Errorf("agentguard: sealing the release credential: %w", err)
	}
	var recorded bool
	err = e.u.control.QueryRow(ctx, `/* pg_sage guard_unfreeze_credential v1 */
 UPDATE sage.guard_cluster_roles SET broker_secret_ct=$3, key_id=$4,
 status='active', rotated_at=clock_timestamp()
 WHERE principal_id=$1 AND cluster_key=$2 AND status <> 'retired'
 RETURNING broker_secret_ct=$3 AND key_id=$4 AND status='active'`,
		r.PrincipalID, r.ClusterKey, []byte(sealed), ring.ActiveKeyID()).Scan(&recorded)
	if err != nil {
		return fmt.Errorf("agentguard: storing the release credential: %w", err)
	}
	if !recorded {
		return fmt.Errorf("agentguard: release credential was not stored")
	}
	return nil
}

// alterRoles restores both roles and sets the new password in one
// transaction, post-checked before it commits.
func (e *unfreezeExec) alterRoles(ctx, lockCtx context.Context, secret string,
	decision int64) error {
	verifier, err := newScramVerifier(secret)
	if err != nil {
		return err
	}
	cr := e.u.role
	tx, err := e.u.target.Pool.Begin(lockCtx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockRoleTx(lockCtx, tx, e.s.cfg.Roles, cr.PrincipalID); err != nil {
		return err
	}
	op := executor.AgentOperation{Action: executor.ActionTypeGuardUnfreeze,
		PrincipalID: cr.PrincipalID, Roles: []string{cr.BrokerRole, cr.LoginRole},
		Arguments: map[string]any{"request_id": e.requestID, "actor": e.req.ActorUserID,
			"principal": cr.PrincipalID, "cluster": cr.ClusterKey, "restore": e.u.attrs}}
	if err := e.attempt.Start(ctx, e.u.target.Pool, tx, decision, op); err != nil {
		return err
	}
	for _, role := range []string{cr.BrokerRole, cr.LoginRole} {
		a := e.u.attrs[role]
		stmt := "ALTER ROLE " + ident(role) + " WITH " +
			alterAttributes(a.Login, a.ConnectionLimit)
		secretPart := ""
		if role == cr.BrokerRole {
			secretPart = " PASSWORD " + literal(verifier)
		}
		if _, err := tx.Exec(ctx, "/* pg_sage guard_unfreeze v1 */ "+stmt+
			secretPart); err != nil {
			return fmt.Errorf("agentguard: %s: %w", stmt, err)
		}
		if secretPart != "" {
			stmt += " PASSWORD '<scram verifier>'"
		}
		e.statements = append(e.statements, stmt)
	}
	if err := e.postCheck(ctx, tx); err != nil {
		return err
	}
	e.commitAttempted = true
	return e.attempt.Commit(ctx, tx, 0)
}

// postCheck reads both roles back: they must have exactly the restored
// attributes.
func (e *unfreezeExec) postCheck(ctx context.Context, tx pgx.Tx) error {
	cr := e.u.role
	rows, err := readRoleAttrs(ctx, tx, []string{cr.BrokerRole, cr.LoginRole}, false)
	if err != nil {
		return err
	}
	if len(rows) != 2 {
		return fmt.Errorf("%w: expected both roles of %s, found %d", ErrPostCheck,
			cr.PrincipalID, len(rows))
	}
	for _, row := range rows {
		if row.attrs != e.u.attrs[row.name] {
			return fmt.Errorf("%w: %s has %+v, want %+v", ErrPostCheck, row.name, row.attrs,
				e.u.attrs[row.name])
		}
	}
	return nil
}

func (e *unfreezeExec) record(ctx context.Context, decisionID int64) (int64, error) {
	before, err := json.Marshal(map[string]any{"principal_id": e.u.role.PrincipalID,
		"cluster_key": e.u.role.ClusterKey, "status": e.u.role.Status})
	if err != nil {
		return 0, fmt.Errorf("agentguard: encoding action state: %w", err)
	}
	after, err := json.Marshal(map[string]any{"restored": e.u.attrs, "rotated": true,
		"reason": e.req.Reason})
	if err != nil {
		return 0, fmt.Errorf("agentguard: encoding action state: %w", err)
	}
	var id int64
	err = e.u.target.Pool.QueryRow(ctx, `/* pg_sage guard_unfreeze_record v1 */
		INSERT INTO sage.action_log (action_type, sql_executed, before_state, after_state,
			outcome, approved_by, approved_at, decision_id, principal_id, approval_id,
			measured_at)
		VALUES ('guard_unfreeze', $1, $2, $3, 'success', $4, now(), NULLIF($5::bigint, 0),
			$6, NULLIF($7::bigint, 0), now())
		RETURNING id`, trimStatements(e.statements), before, after, e.req.ActorUserID,
		decisionID, e.u.role.PrincipalID, e.requestID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("agentguard: guard_unfreeze for %s ran but recording it "+
			"failed: %w", e.u.role.PrincipalID, err)
	}
	executor.RecordPoolOutcome(e.u.target.Pool, executor.ActionTypeGuardUnfreeze, "success")
	return id, nil
}
