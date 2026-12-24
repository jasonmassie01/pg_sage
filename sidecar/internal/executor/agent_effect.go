package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AgentOperation contains policy-approved, credential-free arguments only.
// Never include a generated password, verifier or connection string.
type AgentOperation struct {
	Action      string
	PrincipalID string
	Roles       []string
	Objects     []uint32
	Arguments   map[string]any
}

type AgentAttempt struct {
	exec                        *Executor
	id                          int64
	op                          AgentOperation
	identities                  []byte
	uncertain, applied, settled bool
}

// Never select rolpassword, arbitrary role settings or query text.
// Order memberships by their keys. PostgreSQL 14 and 15 have no membership OID.
const agentRolePrior = `/* pg_sage executor */
SELECT COALESCE(jsonb_agg(jsonb_build_object(
 'oid',oid,'name',rolname,'login',rolcanlogin,'connection_limit',rolconnlimit,
 'bypass_rls',rolbypassrls,'superuser',rolsuper,'create_role',rolcreaterole,
 'create_db',rolcreatedb,'replication',rolreplication,'inherit',rolinherit,
 'membership',(SELECT jsonb_agg(to_jsonb(m) ORDER BY m.roleid,m.member,m.grantor)
   FROM pg_catalog.pg_auth_members m
   WHERE m.member=r.oid OR m.roleid=r.oid)) ORDER BY oid),'[]'),
 COALESCE(jsonb_agg(jsonb_build_array(oid,rolname) ORDER BY oid),'[]')
 FROM pg_catalog.pg_roles r WHERE rolname=ANY($1::text[])`

const agentObjectPrior = `/* pg_sage executor */
 SELECT COALESCE(jsonb_agg(jsonb_build_object(
  'oid',c.oid::bigint,'name',c.relname,'schema',n.nspname,'schema_oid',n.oid::bigint,
  'namespace_acl',n.nspacl,'acl',c.relacl,'owner',c.relowner,
  'columns',(SELECT jsonb_agg(jsonb_build_array(a.attnum,a.attname,a.attacl) ORDER BY a.attnum)
    FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid
    AND a.attnum>0 AND NOT a.attisdropped)) ORDER BY c.oid),'[]')
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE c.oid=ANY($1::oid[])`

type agentReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Start publishes the fence outside the role/grant transaction. Read the
// prior under that transaction's existing lock. If the pool is saturated,
// fail closed within a bounded interval, before touching the target.
func (a *AgentAttempt) Start(ctx context.Context, pool *pgxpool.Pool, q agentReader,
	decision int64, op AgentOperation) error {
	if pool == nil || q == nil || op.Action == "" || op.PrincipalID == "" || op.Arguments == nil ||
		a.id != 0 {
		return errors.New("invalid agent operation or duplicate attempt")
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var roles, objects json.RawMessage
	if err := q.QueryRow(check, agentRolePrior, op.Roles).Scan(&roles, &a.identities); err != nil {
		return fmt.Errorf("inspect agent roles: %w", err)
	}
	if err := q.QueryRow(check, agentObjectPrior, op.Objects).Scan(&objects); err != nil {
		return fmt.Errorf("inspect grant targets: %w", err)
	}
	args, err := json.Marshal(op.Arguments)
	if err != nil {
		return fmt.Errorf("encode agent operation: %w", err)
	}
	a.exec = &Executor{pool: pool}
	a.op = op
	id, err := a.exec.beginEffect(check, specialistEffect{kind: op.Action, decision: decision,
		operation: op.Action + " " + string(args), key: op.Action + ":" + op.PrincipalID,
		before: map[string]any{"principal_id": op.PrincipalID, "roles": roles,
			"objects": objects, "requested_roles": op.Roles}})
	if err != nil {
		return err
	}
	a.id = id
	return nil
}

// CheckRoles prevents later databases in a retirement from applying DROP
// OWNED or dropping a replacement role that reused the approved name.
func (a *AgentAttempt) CheckRoles(ctx context.Context, tx pgx.Tx) error {
	var got []byte
	var roles json.RawMessage
	if err := tx.QueryRow(ctx, agentRolePrior, a.op.Roles).Scan(&roles, &got); err != nil {
		return err
	}
	if !bytes.Equal(got, a.identities) {
		return errTargetChanged
	}
	return nil
}

// Commit settles a transaction-local action and its attempt atomically.
// A zero ID means only one stage of a multi-store operation has finished.
func (a *AgentAttempt) Commit(ctx context.Context, tx pgx.Tx, id int64) error {
	if a.id <= 0 {
		return errors.New("missing agent execution attempt")
	}
	if id > 0 {
		if err := settleAttempt(ctx, tx, a.id, id, nil); err != nil {
			return err
		}
	}
	a.uncertain = true
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	a.applied, a.uncertain, a.settled = true, false, id > 0
	return nil
}

// Applied is for emergency containment, which may signal multiple backends
// outside a transaction before an overall outcome is available.
func (a *AgentAttempt) Applied() { a.applied = true }

// Started distinguishes the first stage from a subsequent transaction.
func (a *AgentAttempt) Started() bool { return a.id > 0 }

// Finish is deferred before any mutation. A committed effect remains fenced
// until its action is identifiable. A pre-commit abort has no effect to retry.
func (a *AgentAttempt) Finish(ctx context.Context, id *int64, result *error) {
	if a.id == 0 || a.settled {
		return
	}
	if *id <= 0 && *result == nil {
		*result = errors.New("missing agent action receipt")
	}
	if a.uncertain {
		*result = fmt.Errorf("%w: inspect agent commit %d: %w", ErrIndeterminate, a.id, *result)
		return
	}
	if a.applied && *result != nil {
		*result = a.exec.unrecorded(ctx, a.id, *result)
		return
	}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := pgx.BeginFunc(clean, a.exec.pool, func(tx pgx.Tx) error {
		action := *id
		if *result != nil {
			err := tx.QueryRow(clean, `/* pg_sage executor */
        INSERT INTO sage.action_log(action_type,sql_executed,outcome,principal_id,decision_id,
          before_state,measured_at)
        SELECT effect_kind,operation,'failed',$2,decision_id,pre_state,now()
        FROM sage.execution_attempt WHERE id=$1 RETURNING id`,
				a.id, a.op.PrincipalID).Scan(&action)
			if err != nil {
				return err
			}
		}
		return settleAttempt(clean, tx, a.id, action, *result)
	})
	if err == nil && *result != nil {
		RecordPoolOutcome(a.exec.pool, a.op.Action, "failed")
	}
	if err != nil {
		*result = fmt.Errorf("%w: inspect agent attempt %d: %w", ErrIndeterminate, a.id,
			errors.Join(*result, err))
	}
}
