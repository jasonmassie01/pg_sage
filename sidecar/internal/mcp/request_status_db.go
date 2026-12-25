package mcp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/changeplan"
)

// RequestStatusReader reads a held item from the table its own page reads,
// on the database's pool (where pg_sage keeps its tables): one bounded,
// parameterized single-row SELECT per read. It never writes.

// statusReadTimeout bounds one status read.
const statusReadTimeout = 5 * time.Second

// StatusPools is a database's pool; an error for a database that is not
// monitored or not connected.
type StatusPools func(ctx context.Context, database string) (*pgxpool.Pool, error)

// RequestStatusReader serves RequestStatusBackend from the stores.
type RequestStatusReader struct{ pools StatusPools }

// NewRequestStatusReader reads through pools.
func NewRequestStatusReader(pools StatusPools) *RequestStatusReader {
	return &RequestStatusReader{pools: pools}
}

type statusRegistrationKey struct{}

// A zero directory ID means the fleet has no numeric registration. Local
// records with a null database_id still belong to the selected physical pool.
func statusRegistration(ctx context.Context) *int64 {
	id, _ := ctx.Value(statusRegistrationKey{}).(int64)
	if id == 0 {
		return nil
	}
	return &id
}

const (
	queueStatusSQL = `/* pg_sage mcp_request_status queue v3 */
 SELECT q.status, COALESCE(q.verification_status,''),q.decided_by,
 COALESCE(r.principal_id,CASE WHEN NOT EXISTS
 (SELECT 1 FROM sage.queue_requester WHERE queue_id=q.id) THEN q.principal_id END,''),
 COALESCE(r.actor,''), COALESCE(a.id,0), COALESCE(a.outcome,'')
 FROM sage.action_queue q
 LEFT JOIN sage.action_log a ON a.id=q.action_log_id
 LEFT JOIN LATERAL (
   SELECT principal_id,actor FROM sage.queue_requester
   WHERE queue_id=q.id AND database_name=$2
     AND ((principal_id=$3 AND $3<>'')
       OR (principal_id='' AND $3='' AND actor=$4 AND transport='mcp'))
   LIMIT 1
 ) r ON true WHERE q.id=$1
 AND ($5::bigint IS NULL OR q.database_id IS NULL OR q.database_id=$5)
 AND ($5 IS NULL OR a.database_id IS NULL OR a.database_id=$5)`
	planStatusSQL = `/* pg_sage mcp_request_status plan v4 */ SELECT p.status,
  CASE WHEN p.origin = 'agent' THEN p.origin_ref ELSE '' END, p.created_by,
  COALESCE(r.state,''), COALESCE(r.ordinal,0), COALESCE(r.verdict,''),
  CASE WHEN r.action_log_id > 0 THEN r.action_log_id::text ELSE '' END,
  CASE WHEN p.status = 'completed' THEN ` + completedEvidenceSQL + ` END
FROM sage.plan p ` + changeplan.HaltedRecoveryJoinSQL + ` WHERE p.id = $1
  AND ($2::bigint IS NULL OR p.database_id IS NULL OR p.database_id = $2)`
	grantStatusSQL = `/* pg_sage mcp_request_status grant v1 */ SELECT status,
  decided_by IS NOT NULL, principal_id FROM sage.guard_grant_requests WHERE id = $1`
	policyStatusSQL = `/* pg_sage mcp_request_status policy v1 */ SELECT status,
  ratified_at IS NOT NULL, COALESCE(proposed_principal_id, ''), proposed_by
FROM sage.policy WHERE id = $1
  AND ($2::bigint IS NULL OR database_id IS NULL OR database_id = $2)`
	// Executions can reference their decision in either direction. Read at
	// most two matches to establish whether there is one unambiguous result.
	decisionStatusSQL = `/* pg_sage mcp_request_status decision v2 */ SELECT d.verdict,
  d.resolved_at IS NOT NULL, d.queue_id, COALESCE(d.principal_id, ''),
  a.n, COALESCE(a.id,0), COALESCE(a.outcome,'')
FROM sage.decision d CROSS JOIN LATERAL (
  SELECT count(*) AS n, min(id) AS id, min(outcome) AS outcome,
    bool_and(($2::bigint IS NULL OR database_id IS NULL OR database_id=$2)
        AND (decision_id IS NULL OR decision_id=d.id)) AS scoped
  FROM (SELECT id, outcome, decision_id, database_id FROM sage.action_log
        WHERE d.queue_id IS NULL AND (decision_id=d.id OR id=d.action_log_id)
        LIMIT 2) matches
) a
WHERE d.evidence_id=$1 AND a.scoped IS DISTINCT FROM false
  AND ($2 IS NULL OR d.database_id IS NULL OR d.database_id=$2)`
)

// RequestStatus reads q's item.
func (r *RequestStatusReader) RequestStatus(ctx context.Context, q RequestQuery) (
	RequestRecord, error) {
	if r == nil || r.pools == nil {
		return RequestRecord{}, ErrProductionDependencyUnavailable
	}
	pool, err := r.pools(ctx, q.Database)
	if err != nil {
		return RequestRecord{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, statusReadTimeout)
	defer cancel()
	record, err := readStatus(ctx, pool, q)
	if errors.Is(err, pgx.ErrNoRows) {
		return RequestRecord{}, fmt.Errorf("%s: %w", handleOf(q), ErrRequestNotFound)
	}
	if err != nil {
		return RequestRecord{}, fmt.Errorf("read status of %s on %s: %w", handleOf(q),
			q.Database, err)
	}
	return record, nil
}

func readStatus(ctx context.Context, pool *pgxpool.Pool, q RequestQuery) (RequestRecord,
	error) {
	if q.Kind == "change" {
		return readDecision(ctx, pool, q.ID)
	}
	id, err := strconv.ParseInt(q.ID, 10, 64)
	if err != nil {
		return RequestRecord{}, pgx.ErrNoRows
	}
	switch q.Kind {
	case "change_approval":
		return readQueue(ctx, pool, id, q.Database)
	case "plan":
		return readPlanStatus(ctx, pool, id)
	case "fact":
		var status, actor string
		err = pool.QueryRow(ctx, `SELECT status,proposed_by FROM sage.facts
 WHERE id=$1 AND source='agent'`, id).Scan(&status, &actor)
		if err != nil {
			return RequestRecord{}, err
		}
		if status == "proposed" {
			return owned(record("pending", "", "A person needs to answer.", false), "", actor), nil
		}
		return owned(record(status, byPerson, "The note is "+status+".", true), "", actor), nil
	case "agent_request":
		var status, principal string
		var decided bool
		err = pool.QueryRow(ctx, grantStatusSQL, id).Scan(&status, &decided, &principal)
		return owned(grantState(status, decided), principal, ""), err
	case "policy_exception":
		var status, principal, actor string
		var ratified bool
		err = pool.QueryRow(ctx, policyStatusSQL, id, statusRegistration(ctx)).
			Scan(&status, &ratified, &principal, &actor)
		return owned(policyState(status, ratified), principal, actor), err
	}
	return RequestRecord{}, pgx.ErrNoRows
}

func readPlanStatus(ctx context.Context, pool *pgxpool.Pool, id int64) (RequestRecord, error) {
	var status, principal, actor string
	var r changeplan.Recovery
	var stages []stageEvidence
	err := pool.QueryRow(ctx, planStatusSQL, id, statusRegistration(ctx)).
		Scan(&status, &principal, &actor, &r.State, &r.Step, &r.Verdict, &r.ActionID, &stages)
	if err != nil {
		return RequestRecord{}, err
	}
	// Legacy agent tokens stored the proposing token ID or actor in
	// origin_ref. Require that same identity AND the stored actor. Never
	// let an actor label stand in for a principal ID.
	p, ok := PrincipalFromContext(ctx)
	if ok && p.Kind == KindAgent && p.PrincipalID == "" && !agentguard.ValidID(principal) {
		if _, ref := proposer(ctx); ref == principal {
			principal = ""
		}
	}
	rec := owned(planState(status), principal, actor)
	if status == "completed" {
		rec.noteCompletion(stages)
	}
	if r.State != "" {
		title, next := r.Guidance(id)
		rec.Recovery = &r
		rec.Outcome = title + ". " + next
	}
	return rec, nil
}

// The plan and its stage evidence come from the same read. Stage ordinals
// are bounded to 1..50. Only a skipped stage needs its audit history, and
// two matching transitions already establish ambiguity. Never expose a
// free-form event detail or stage reason in a status receipt.
const completedEvidenceSQL = `(
 SELECT json_agg(json_build_object('ordinal', s.ordinal, 'state', s.state,
    'reason', proof.reason) ORDER BY s.ordinal)
 FROM sage.plan_step s
 LEFT JOIN LATERAL (
   SELECT CASE WHEN count(*) = 1 THEN min(reason) END AS reason FROM (
     SELECT CASE
       WHEN e.detail->'ordinal' IS DISTINCT FROM to_jsonb(s.ordinal) THEN NULL
       WHEN s.kind = 'check' AND e.created_at <= s.resumed_at AND e.kind = 'step_executed'
         AND e.detail @> '{"from":"pending","to":"failed","passed":false}'
         THEN 'check_failed_then_resumed'
       WHEN s.resumed_at IS NULL AND e.kind = 'verdict'
         AND e.detail @> '{"from":"pending","to":"skipped"}'
         AND e.detail->>'reason' = s.state_reason
         AND s.state_reason IN ('predecessor_skipped','predecessor_reverted')
         THEN s.state_reason
     END AS reason
     FROM sage.plan_event e
     WHERE s.state = 'skipped' AND s.verdict IS NULL AND s.action_log_id IS NULL
       AND e.plan_id = p.id AND e.plan_hash = p.plan_hash AND e.step_id = s.id
       AND e.kind IN ('step_started','step_executed','step_reverted','verdict')
     LIMIT 2
   ) candidates
 ) proof ON true
 WHERE s.plan_id = p.id
)`

type stageEvidence struct {
	State changeplan.StepState `json:"state"`
	skippedStage
}

type skippedStage struct {
	Ordinal int    `json:"ordinal"`
	Reason  string `json:"reason,omitempty"`
}

type completedStages struct {
	Kept       int `json:"kept"`
	Skipped    int `json:"skipped"`
	Reverted   int `json:"reverted"`
	Unresolved int `json:"unresolved"`
	skips      []skippedStage
}

func (r *RequestRecord) noteCompletion(stages []stageEvidence) {
	var counts completedStages
	var failed []string
	for _, stage := range stages {
		switch stage.State {
		case changeplan.StateKept:
			counts.Kept++
		case changeplan.StateSkipped:
			counts.Skipped++
			counts.skips = append(counts.skips, stage.skippedStage)
			if stage.Reason == "check_failed_then_resumed" {
				failed = append(failed, strconv.Itoa(stage.Ordinal))
			}
		case changeplan.StateReverted:
			counts.Reverted++
		default:
			counts.Unresolved++
		}
	}
	if len(stages) > 0 && counts.Kept == len(stages) {
		r.Outcome = "every step ran and was judged"
		return
	}
	r.stages = &counts
	if len(stages) == 0 {
		return
	}
	resume := ""
	if len(failed) > 0 {
		noun := "check"
		if len(failed) > 1 {
			noun = "checks"
		}
		resume = " A person resumed after failed " + noun + " " + strings.Join(failed, ", ") + "."
	}
	r.Outcome = fmt.Sprintf("Plan completed with %d kept, %d skipped, %d reverted "+
		"and %d unresolved.%s Inspect get_plan before relying on the change.",
		counts.Kept, counts.Skipped, counts.Reverted, counts.Unresolved, resume)
}

func readQueue(ctx context.Context, pool *pgxpool.Pool, id int64,
	database string) (RequestRecord, error) {
	p, _ := PrincipalFromContext(ctx)
	var status, verification, principal, actor, outcome string
	var actionID int64
	var decidedBy *int
	err := pool.QueryRow(ctx, queueStatusSQL, id, database, p.PrincipalID, ActorFromContext(ctx),
		statusRegistration(ctx)).Scan(&status, &verification, &decidedBy, &principal, &actor,
		&actionID, &outcome)
	if err != nil {
		return RequestRecord{}, err
	}
	state := queueState(status, verification, decidedBy)
	if status == "executed" || status == "rolled_back" {
		state = withActionStatus(state, actionID, outcome)
	}
	return owned(state, principal, actor), nil
}

// readDecision: a withheld decision that queued an approval follows that
// queue row; the decision's principal still owns it.
func readDecision(ctx context.Context, pool *pgxpool.Pool, evidenceID string) (
	RequestRecord, error) {
	var verdict, principal, outcome string
	var resolved bool
	var queueID *int64
	var matches, actionID int64
	err := pool.QueryRow(ctx, decisionStatusSQL, evidenceID, statusRegistration(ctx)).
		Scan(&verdict, &resolved, &queueID, &principal, &matches, &actionID, &outcome)
	if err != nil {
		return RequestRecord{}, err
	}
	if matches > 1 {
		rec := RequestRecord{State: stateUnknown, MultipleActions: true,
			Outcome: "Several actions share this decision. Review their individual outcomes."}
		return owned(rec, principal, ""), nil
	}
	if queueID == nil {
		state := decisionState(verdict, resolved, matches == 1)
		return owned(withActionStatus(state, actionID, outcome), principal, ""), nil
	}
	record, err := readQueue(ctx, pool, *queueID, "")
	if err != nil {
		return RequestRecord{}, err
	}
	return owned(record, principal, ""), nil
}

func owned(record RequestRecord, principal, actor string) RequestRecord {
	record.OwnerPrincipalID, record.OwnerActor = principal, actor
	return record
}
