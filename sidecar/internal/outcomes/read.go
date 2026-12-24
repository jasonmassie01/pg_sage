package outcomes

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/change"
)

// Querier runs the ledger's one read (*pgxpool.Pool, pgx.Conn or a Tx).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Query is a ledger read: the changes executed at or after Now - Since,
// newest first. Verdict ("" all) and Evidence ("" all; a decision's or a
// credited incident's evidence id) filter them; Limit rows are returned.
type Query struct {
	PlanID   int64 // exact plan action IDs; independent of the recency window
	ActionID int64 // one executed stage, requires PlanID and its cited Evidence
	Since    time.Duration
	Now      time.Time
	Verdict  string
	Evidence string
	Limit    int
}

const ledgerContext = `
 LEFT JOIN sage.findings f ON f.id = al.finding_id` + ledgerDetails

const ledgerDetails = `
 LEFT JOIN LATERAL (SELECT q.reason, q.decided_by FROM sage.action_queue q
   WHERE q.action_log_id = al.id ORDER BY q.id DESC LIMIT 1) q ON true
 LEFT JOIN LATERAL (
   (SELECT d.evidence_id, d.reason FROM sage.decision d WHERE d.id = al.decision_id)
   UNION ALL
   (SELECT d.evidence_id, d.reason FROM sage.decision d WHERE d.action_log_id = al.id
     ORDER BY d.id DESC LIMIT 1)
   LIMIT 1) d ON true`

// Each query reads the entire row in a single snapshot, including a verdict
// or reversal recorded concurrently. Failed actions changed nothing.
const ledgerColumns = `/* pg_sage */ SELECT al.id, al.executed_at, al.action_type,
 al.outcome, COALESCE(al.rollback_sql, ''), al.toil_minutes_saved::float8,
 COALESCE(NULLIF(q.reason, ''), NULLIF(f.title, ''), NULLIF(d.reason, ''),
   COALESCE(al.justification, '')),
 (al.approved_by IS NOT NULL OR q.decided_by IS NOT NULL), al.principal_id IS NOT NULL,
 COALESCE(d.evidence_id, ''), al.finding_id,
 COALESCE(o.verdict, ''), o.predicted, o.observed, COALESCE(o.reason, ''),
 st.plan_id, COALESCE(st.verdict, ''), st.expected_pct::float8,
 COALESCE(st.expected_direction, ''), COALESCE(st.metric, ''),
 COALESCE(st.expected_source, ''), COALESCE(st.pack_hash, ''),`

const ledgerActions = `
 FROM sage.action_log al
 LEFT JOIN sage.action_outcome o ON o.action_log_id = al.id` + ledgerContext

// $1 cutoff, $2 evidence id ("" any), $3 row cap, $4 plan ID (0 all).
// Type $4 in FROM, resolved before SELECT, to avoid narrowing to int4.
const ledgerSQL = ledgerColumns + `
 CASE WHEN $4::bigint > 0 THEN (
   SELECT ev.detail->'measurement' FROM sage.plan_event ev
   WHERE ev.plan_id=$4 AND ev.step_id=st.id AND ev.detail ? 'measurement'
   ORDER BY ev.id DESC LIMIT 1) END` + ledgerActions + `
 LEFT JOIN (SELECT DISTINCT ON (ps.action_log_id) ps.action_log_id, ps.plan_id, ps.id,
     ps.verdict, ps.expected_pct, ps.expected_direction, ps.metric, ps.expected_source,
     p.pack_hash
   FROM sage.plan_step ps JOIN sage.plan p ON p.id = ps.plan_id
   WHERE ps.action_log_id IS NOT NULL AND ($4::bigint=0 OR ps.plan_id=$4)
   ORDER BY ps.action_log_id, ps.id DESC) st ON st.action_log_id = al.id
 WHERE (($4::bigint=0 AND al.executed_at >= $1) OR
   ($4::bigint > 0 AND al.id IN (SELECT action_log_id FROM sage.plan_step WHERE plan_id=$4)))
   AND al.outcome <> 'failed'
   AND ($2 = '' OR d.evidence_id = $2 OR EXISTS (SELECT 1 FROM sage.incident_avoided i
     WHERE i.action_log_id = al.id AND i.evidence_id = $2))
 ORDER BY al.executed_at DESC, al.id DESC
 LIMIT $3`

// A stage key need not be the decision or incident key. Tie it to the
// executed step before any limit. An action with ambiguous ownership gives
// no answer. A step_reverted event can mark the *start* of a reversal.
const stageSQL = ledgerColumns + `
 (SELECT ev.detail->'measurement' FROM sage.plan_event ev
   WHERE ev.plan_id=st.plan_id AND ev.step_id=st.id AND ev.plan_hash=st.plan_hash
     AND ev.detail ? 'measurement' ORDER BY ev.id DESC LIMIT 1),
 CASE WHEN al.outcome IN ('rolled_back','reverted','already_restored') THEN 'rolled_back'
   WHEN EXISTS (SELECT 1 FROM sage.execution_attempt x WHERE x.source_action_id=al.id
     AND x.state IN ('indeterminate','executed_but_unrecorded')) THEN 'rolling_back'
   WHEN al.outcome IN ('rollback_failed','rolling_back','rollback_skipped','rollback_withheld')
     THEN al.outcome
   WHEN st.state='reverted' AND EXISTS (SELECT 1 FROM sage.plan_event ev
     WHERE ev.plan_id=st.plan_id AND ev.step_id=st.id AND ev.plan_hash=st.plan_hash
       AND ev.kind='step_reverted' AND ev.detail->>'to'='reverted') THEN 'rolled_back'
   WHEN st.state IN ('reverting','reverted') THEN 'rolling_back'
   WHEN st.state='failed' AND st.verdict IS NOT NULL THEN 'rollback_failed'
   ELSE '' END` + ledgerActions + `
 JOIN (SELECT ps.*, p.pack_hash, p.plan_hash
   FROM sage.plan_step ps JOIN sage.plan p ON p.id=ps.plan_id
   WHERE ps.plan_id=$2::bigint AND ps.kind='action'
     AND ps.state IN ('executed','judging','kept','halted','reverting','reverted','failed')
     AND $3::text=ANY(ps.evidence_ids)) st ON st.action_log_id=al.id
 WHERE al.id=$1::bigint AND al.outcome<>'failed'
   AND NOT EXISTS (SELECT 1 FROM sage.plan_step other
     WHERE other.action_log_id=al.id AND other.id<>st.id)`

func (q Query) queryRows(ctx context.Context, db Querier, database string) (pgx.Rows, error) {
	if q.ActionID == 0 {
		return db.Query(ctx, ledgerSQL, cutoff(q.Now, q.Since), q.Evidence, MaxLimit+1, q.PlanID)
	}
	if q.ActionID < 0 || q.PlanID <= 0 || strings.TrimSpace(q.Evidence) == "" ||
		database == "" || database == "all" {
		return nil, fmt.Errorf("stage requires one database, plan, action and evidence key")
	}
	return db.Query(ctx, stageSQL, q.ActionID, q.PlanID, q.Evidence)
}

// Read reads database's ledger for q. An error names the database.
func Read(ctx context.Context, db Querier, database string, q Query) (Result, error) {
	rows, err := q.queryRows(ctx, db, database)
	if err != nil {
		return Result{}, fmt.Errorf("read outcomes: %s: %w", database, err)
	}
	all, err := scanRows(rows, database, q.ActionID > 0)
	if err != nil {
		return Result{}, fmt.Errorf("read outcomes: %s: %w", database, err)
	}
	res := Result{Since: FormatSince(q.Since), Errors: []ReadError{}}
	if len(all) > MaxLimit {
		all, res.Truncated = all[:MaxLimit], true
	}
	all = filterVerdict(all, q.Verdict)
	res.Summary = Summarize(all)
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if len(all) > limit {
		all = all[:limit]
	}
	if q.PlanID > 0 || q.Evidence != "" {
		for i := range all {
			all[i] = withPlanLinks(all[i])
			all[i].MatchedEvidenceID = q.Evidence
		}
	}
	res.Rows = all
	return res, nil
}

// scanned is one result row before it becomes a Row.
type scanned struct {
	outcome, rollbackSQL, why, outcomeVerdict, reason, stepVerdict string
	saved                                                          *float64
	approved, agent                                                bool
	predicted, observed                                            []byte
	step                                                           stepExpect
}

func (s *scanned) targets(r *Row) []any {
	return []any{&r.ActionID, &r.ExecutedAt, &r.ActionType, &s.outcome,
		&s.rollbackSQL, &s.saved, &s.why, &s.approved, &s.agent, &r.EvidenceID,
		&r.FindingID, &s.outcomeVerdict, &s.predicted, &s.observed, &s.reason,
		&r.PlanID, &s.stepVerdict, &s.step.pct, &s.step.direction, &s.step.metric,
		&s.step.source, &r.PackHash, &r.PlanMeasurement}
}

func scanRows(rows pgx.Rows, database string, stage bool) ([]Row, error) {
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var r Row
		var s scanned
		var recovery string
		targets := s.targets(&r)
		if stage {
			targets = append(targets, &recovery)
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		r = build(r, s, database)
		if stage {
			r = s.confirmStage(r, recovery)
		} else {
			view := change.FromAction(s.outcome, s.outcomeVerdict)
			r.Info = &view
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Apply the activity ledger's conservative verdict and measurement rules.
func (s scanned) confirmStage(r Row, recovery string) Row {
	a := ActivityRow{Row: r}
	facts := activityScan{scanned: s, latest: s.stepVerdict,
		regressed: s.outcomeVerdict == VerdictRegressed || s.stepVerdict == VerdictRegressed ||
			s.outcome == VerdictRegressed}
	facts.setDecision(&a)
	if recovery != "" {
		a.RollbackState = recovery
	}
	return a.Row
}

// Keep ordinary ledger payloads stable and add exact links before a JS
// client can round an unsafe integer. The activity feed sends text for all IDs.
func exactLink(id *int64) string {
	if id == nil || *id < 1<<53 {
		return ""
	}
	return strconv.FormatInt(*id, 10)
}

func withPlanLinks(r Row) Row {
	r.ActionIDText = exactLink(&r.ActionID)
	r.FindingIDText = exactLink(r.FindingID)
	r.PlanIDText = exactLink(r.PlanID)
	return r
}

func build(r Row, s scanned, database string) Row {
	r.Database, r.What, r.Why = database, Label(r.ActionType), s.why
	r.ExecutedAt = r.ExecutedAt.UTC()
	r.Verdict = verdictOf(s.outcomeVerdict, s.stepVerdict, s.outcome)
	if len(r.PlanMeasurement) > 0 && s.stepVerdict != "" {
		r.Verdict = s.stepVerdict
	}
	r.RollbackState = rollbackStateOf(s.outcome, s.rollbackSQL)
	r.Measured, r.MeasuredReason = measuredOf(r.Verdict, s.observed, s.reason)
	r.Expected = expectedOf(s.predicted, s.step)
	r.Tier = tierOf(s.predicted)
	switch {
	case r.PlanID != nil:
		r.Origin = OriginPlan
	case s.approved:
		r.Origin = OriginApproved
	case s.agent:
		r.Origin = OriginAgent
	default:
		r.Origin = OriginAutonomous
	}
	if s.saved != nil {
		h := round(*s.saved/60, 2)
		r.SavedHours = &h
	}
	return r
}
