package changeplan

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/notify"
)

const recoveryBatch = 10

// A halt is stored on the monitored database. The dispatcher may run on an
// entirely different control pool, so the chained halt event is the intent.
// The outbox marker outlives the 24-hour replay window by six days.
type recoveryFeed struct {
	monitor int
	active  func() bool
	mu      sync.Mutex
	after   int64
	next    time.Time
}

// BindRecovery binds the installed runtime before its first tick. No outbox
// means no replay. Direct senders keep their original one-shot semantics.
func (e *Engine) BindRecovery(ctx context.Context, monitor int) {
	d, ok := e.cfg.Notify.(*notify.Dispatcher)
	if !ok || d == nil {
		return
	}
	check := func(ctx context.Context, ticket string) (bool, error) {
		return e.checkRecovery(ctx, monitor, ticket)
	}
	if active := d.BindPlanRecovery(ctx, e.cfg.Database, check); active != nil {
		e.recoveries = &recoveryFeed{monitor: monitor, active: active}
	}
}

// Scope uses the current physical database and the logical registration.
// Managed services can revoke pg_control_system. Use it only when granted.
// Only the fingerprint is stored, and it never goes to a notification channel.
const recoveryScopeStart = `pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
	pg_catalog.jsonb_build_array($1::text, $2::integer, pg_catalog.current_database(),
		(SELECT oid::bigint FROM pg_catalog.pg_database
		  WHERE datname = pg_catalog.current_database()), `
const recoveryScopeEnd = `)::text, 'UTF8')), 'hex')`
const recoveryScopeSQL = recoveryScopeStart + `NULL::text` + recoveryScopeEnd
const clusterScopeSQL = recoveryScopeStart +
	`(pg_catalog.pg_control_system()).system_identifier::text` + recoveryScopeEnd

// PostgreSQL checks function access even inside a CASE branch it never
// visits. Choose between two constant expressions before sending the query.
func recoveryScopeExpr(ctx context.Context, q querier) (string, error) {
	var granted bool
	err := q.QueryRow(ctx, `/* pg_sage */ SELECT COALESCE(pg_catalog.has_function_privilege(
		pg_catalog.to_regprocedure('pg_catalog.pg_control_system()'), 'EXECUTE'), false)`).
		Scan(&granted)
	if err != nil {
		return "", err
	}
	if granted {
		return clusterScopeSQL, nil
	}
	return recoveryScopeSQL, nil
}

// stampRecovery runs inside the same transaction as the halt, without a
// second pool acquisition. An unavailable identity must never undo a halt.
func (e *Engine) stampRecovery(ctx context.Context, tx pgx.Tx, planID int64,
	detail map[string]any, evt *notify.Event) bool {
	// A leader losing its lease can still commit a halt. Always record its
	// intent here. The post-commit dispatch and send each check current ownership.
	var at time.Time
	var scope string
	err := pgx.BeginFunc(ctx, tx, func(probe pgx.Tx) error {
		expr, err := recoveryScopeExpr(ctx, probe)
		if err != nil {
			return err
		}
		return probe.QueryRow(ctx, `/* pg_sage */ SELECT now(), `+expr,
			e.cfg.Database, e.recoveries.monitor).Scan(&at, &scope)
	})
	if err != nil {
		e.cfg.LogFn("plan", "plan %d: recovery page has no confirmed database identity", planID)
		return false
	}
	ticket := fmt.Sprintf("%d/%s", planID, uuid.NewString())
	detail[notify.DataRecoveryTicket], detail["recovery_scope"] = ticket, scope
	// An originally missing receipt can be inspected. Losing or replacing
	// the original action link must never authorize a page for another action.
	action, _ := evt.Data["action_id"].(string)
	detail["recovery_action_id"] = action
	stampPage(evt, ticket, at)
	return true
}

func stampPage(evt *notify.Event, ticket string, at time.Time) {
	evt.Data[notify.DataRecoveryTicket] = ticket
	evt.Data[notify.DataRecoveryUntil] = at.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)
	evt.DedupKey += ":" + ticket
	evt.Body = "Halt recorded " + at.UTC().Format("2006-01-02 15:04:05 UTC") + ". " + evt.Body
}

type recoveryIncident struct {
	planID, stepID int64
	step           int
	actionID       *int64
	verdict        string
	ticket         string
	at             time.Time
	wait           bool
}

// Pick the latest halt before checking eligibility. A prior marked halt
// must not explain another halt. Operator rollback is authoritative even
// when the historical step is still failed. Do not use the capped Inbox.
const recoveryReadSQL = `/* pg_sage */ SELECT p.id, st.id, st.ordinal, st.action_log_id,
	st.verdict, h.detail->>'recovery_ticket', h.created_at,
	(pg_catalog.pg_is_in_recovery() OR a.outcome IS NOT DISTINCT FROM 'rolling_back'
	 OR (st.action_log_id IS NOT NULL AND a.id IS NULL)) AS waiting
	FROM sage.plan p
	JOIN LATERAL (
		SELECT plan_hash, detail, created_at FROM sage.plan_event
		WHERE plan_id = p.id AND kind = 'halted' ORDER BY id DESC LIMIT 1
	) h ON h.plan_hash = p.plan_hash
	JOIN sage.plan_step st ON st.plan_id = p.id AND st.ordinal::text = h.detail->>'ordinal'
	LEFT JOIN sage.action_log a ON a.id = st.action_log_id
	WHERE p.id > $3 AND ($4::bigint = 0 OR p.id = $4)
	  AND p.status = 'halted' AND p.updated_at > now() - interval '24 hours'
	  AND st.state = 'failed' AND st.kind = 'action' AND st.resumed_at IS NULL
	  AND st.verdict = h.detail->>'verdict' AND h.detail->>'step_state' = 'failed'
	  AND h.created_at > now() - interval '24 hours' AND h.created_at <= now()
	  AND h.detail->>'recovery_ticket' IS NOT NULL
	  AND h.detail->>'recovery_action_id' = COALESCE(st.action_log_id::text, '')
	  AND COALESCE(a.outcome,'') NOT IN ('rolled_back','reverted')
	  AND h.detail->>'recovery_scope' = `

func (e *Engine) incidents(ctx context.Context, monitor int, after, only int64) (
	[]recoveryIncident, error) {
	expr, err := recoveryScopeExpr(ctx, e.cfg.Pool)
	if err != nil {
		return nil, err
	}
	query := recoveryReadSQL + expr + ` ORDER BY p.id LIMIT $5`
	rows, err := e.cfg.Pool.Query(ctx, query, e.cfg.Database, monitor,
		after, only, recoveryBatch)
	if err != nil {
		return nil, err
	}
	// CollectRows releases the source connection before any control-pool work.
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (recoveryIncident, error) {
		var i recoveryIncident
		err := row.Scan(&i.planID, &i.stepID, &i.step, &i.actionID, &i.verdict,
			&i.ticket, &i.at, &i.wait)
		return i, err
	})
}

func ticketPlan(ticket string) int64 {
	raw, nonce, ok := strings.Cut(ticket, "/")
	plan, err := strconv.ParseInt(raw, 10, 64)
	if !ok || err != nil || plan <= 0 || uuid.Validate(nonce) != nil {
		return 0
	}
	return plan
}

var errRecoveryWait = errors.New("awaiting a current recovery receipt")

// checkRecovery is the last eligibility check before a channel send. A worker
// on a follower or during a handover defers without consuming a send attempt.
func (e *Engine) checkRecovery(ctx context.Context, monitor int, ticket string) (bool, error) {
	id := ticketPlan(ticket)
	if id == 0 {
		return false, nil
	}
	if !e.cfg.Leader() {
		return false, errRecoveryWait
	}
	rows, err := e.incidents(ctx, monitor, 0, id)
	if err != nil || !e.cfg.Leader() || (len(rows) > 0 && rows[0].wait) {
		return false, errRecoveryWait
	}
	return len(rows) == 1 && rows[0].ticket == ticket, nil
}

func (r *recoveryFeed) start(now time.Time) (int64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Before(r.next) {
		return 0, false
	}
	r.next = now.Add(time.Minute)
	return r.after, true
}

func (r *recoveryFeed) advance(id int64) {
	r.mu.Lock()
	r.after = id
	r.mu.Unlock()
}

// replayRecovery runs after normal plan work with a bounded time budget. A
// cursor rotates past already scheduled incidents and unavailable channels.
func (e *Engine) replayRecovery(ctx context.Context) {
	r := e.recoveries
	if r == nil || !r.active() || !e.cfg.Leader() {
		return
	}
	after, due := r.start(e.cfg.Now())
	if !due {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := e.incidents(qctx, r.monitor, after, 0)
	if err != nil {
		e.cfg.LogFn("plan", "recovery pages: could not check recent halted plans")
		return
	}
	for _, i := range rows {
		if qctx.Err() != nil || !r.active() || !e.cfg.Leader() {
			return
		}
		r.advance(i.planID)
		if i.wait || ticketPlan(i.ticket) != i.planID {
			continue
		}
		rec := newRecovery(StateFailed, i.step, i.actionID, Outcome(i.verdict))
		evt := e.recoveryEvent(Plan{ID: i.planID}, Step{ID: i.stepID}, rec)
		stampPage(&evt, i.ticket, i.at)
		if err := e.cfg.Notify.Dispatch(qctx, evt); err != nil {
			e.cfg.LogFn("plan", "plan %d: recovery page dispatch unavailable", i.planID)
		}
	}
	if len(rows) < recoveryBatch {
		r.advance(0)
	}
}
