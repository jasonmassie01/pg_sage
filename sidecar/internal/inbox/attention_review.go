package inbox

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/handoff"
)

// The active review is unique per database. Older runs matter only for
// unconfirmed clone cleanup. Read only the latest receipt per stage and
// the four fields the custody check needs. No model reports, usage, history
// rollups or generated proposals are loaded for ordinary historical rows.
const reviewCandidatesSQL = `/* pg_sage */ SELECT i.run_id,i.state,i.revision,i.deadline,
 i.next_wake,i.updated_at,statement_timestamp(),i.physical_database,i.database_oid,
 b.run_id IS NOT NULL AS linked,
 coalesce(req.attempt,0),req.started_at,coalesce(res.attempt,0),coalesce(res.state,''),
 CASE WHEN jsonb_typeof(res.output)='object' THEN jsonb_build_object(
  'cleaned',res.output->'cleaned','receipt_id',res.output->'receipt_id',
  'clone_state',res.output->'clone_state','error_class',res.output->'error_class')
 ELSE '[]'::jsonb END
 FROM sage.review_investigation i
 JOIN sage.review_run r ON r.id=i.run_id AND r.database_name=i.database_name
 LEFT JOIN sage.review_proposal b ON b.run_id=i.run_id AND b.database_name=i.database_name
 LEFT JOIN LATERAL (
  SELECT attempt,state,started_at FROM sage.review_stage_run
   WHERE run_id=i.run_id AND stage='experiment_requested' ORDER BY attempt DESC LIMIT 1
 ) req ON req.state='done'
 LEFT JOIN LATERAL (
  SELECT attempt,state,output FROM sage.review_stage_run
   WHERE run_id=i.run_id AND stage='experiment' ORDER BY attempt DESC LIMIT 1
 ) res ON res.state<>'skipped'
 WHERE i.database_name=$1 AND i.physical_database=current_database()
  AND i.database_oid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
  AND i.reviewer_oid=(SELECT oid FROM pg_catalog.pg_roles WHERE rolname=current_user)
  AND i.history_id=$2 AND i.actor='sage-review/v1' AND i.objective='query_regression'
  AND i.profile='review_telemetry_v1' AND r.kind='review' AND r.status IN ('done','partial')
  AND ((i.deadline>statement_timestamp() AND (i.state='waiting_operator'
       OR (i.state IN ('waiting_observation','queued')
           AND i.next_wake<statement_timestamp()-interval '15 minutes')))
    OR req.attempt IS NOT NULL OR res.attempt IS NOT NULL)
 ORDER BY linked DESC,(req.attempt IS NOT NULL OR res.attempt IS NOT NULL) DESC,
  i.updated_at,i.run_id`

// Match the coordinator's three history scopes. A local database, a
// dedicated meta partition and the meta database's own legacy NULL rows
// cannot share a review just because a name and run number agree.
func reviewScope(i *fleet.DatabaseInstance) (int, error) {
	st := histstore.Resolve(i.Pool)
	if st.DB() == nil || st.Scoped() && st.DatabaseID() != i.DatabaseID {
		return 0, ErrUnavailable
	}
	if predicate, _ := st.Bind("{db:q}"); !st.Scoped() && predicate != "true" {
		return -1, nil
	}
	return st.DatabaseID(), nil
}

type reviewCandidate struct {
	view       coordinator.View
	since, now time.Time
	physical   string
	oid        uint32
	linked     bool
}

func (c *reviewCandidate) scheduled() bool {
	switch c.view.State {
	case "waiting_operator", "waiting_observation", "queued":
		return true
	}
	return false
}

func (c *reviewCandidate) scan(rows pgx.Rows) error {
	var req, res coordinator.Stage
	var started *time.Time
	v := &c.view
	err := rows.Scan(&v.RunID, &v.State, &v.Revision, &v.Deadline, &v.NextWake, &c.since, &c.now,
		&c.physical, &c.oid, &c.linked, &req.Attempt, &started, &res.Attempt, &res.State, &res.Output)
	if err != nil {
		return err
	}
	if started != nil {
		req.StartedAt, req.Name, req.State = *started, "experiment_requested", "done"
		v.Stages = append(v.Stages, req)
	}
	if res.State != "" {
		res.Name = "experiment"
		v.Stages = append(v.Stages, res)
	}
	return nil
}

// Filter actual duties before the limit. One source cannot monopolize a
// pooled connection while loading the authoritative linked review by ID.
func readReviewCandidates(ctx context.Context, i *fleet.DatabaseInstance, history int) (
	[]reviewCandidate, error) {
	rows, err := i.Pool.Query(ctx, reviewCandidatesSQL, i.Name, history)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reviewCandidate
	for rows.Next() {
		var c reviewCandidate
		if err := c.scan(rows); err != nil {
			return nil, err
		}
		v := &c.view
		if !c.scheduled() {
			if duty, _ := cloneResponsibility(i.Name, v, c.now); duty.Owner != "admin" {
				continue
			}
		}
		out = append(out, c)
		if len(out) > attentionCap {
			break
		}
	}
	return out, rows.Err()
}

func investigationAttention(ctx context.Context, i *fleet.DatabaseInstance) ([]Item, error) {
	history, err := reviewScope(i)
	if err != nil {
		return nil, err
	}
	candidates, err := readReviewCandidates(ctx, i, history)
	if err != nil {
		return nil, err
	}
	var out []Item
	for n, c := range candidates {
		if n == attentionCap {
			return out, errSourceLimited
		}
		v := &c.view
		// Only the active review or a proposal needs more than the custody
		// projection. ByID revalidates the handoff, action and physical binding.
		if c.linked || c.scheduled() {
			v, err = coordinator.ByID(ctx, i.Pool, i.Name, v.RunID)
			if err != nil {
				return nil, err
			}
			if v == nil || v.HistoryID != history {
				continue
			}
		}
		it := reviewAttention(i.Name, v, c.since, c.now)
		if it == nil {
			continue
		}
		if it.Attention.Category == "lock_overdue" {
			p := v.Discovery.Pilot
			if p.PhysicalDatabase != c.physical || p.DatabaseOID != c.oid {
				continue
			}
		}
		out = append(out, *it)
	}
	return out, nil
}

func reviewAttention(db string, v *coordinator.View, since, now time.Time) *Item {
	b := handoff.Build(db, v, now)
	if b.RunID == "" {
		return nil
	}
	a := &Attention{RunID: b.RunID, PlanID: b.PlanID, ActionID: b.ActionID, State: v.State}
	var due *time.Time
	risk := RiskModerate
	clone, receipt := cloneResponsibility(db, v, now)
	if clone.Owner == "admin" && clone.Task == "inspect" {
		a.Category, a.ReceiptID, risk = cloneCleanup, receipt, RiskHigh
		// The linked change and an urgent failed reversal keep their original
		// meaning. Otherwise show the independent administrator cleanup task.
		if b.Task != "recover" {
			b.Owner, b.Task, b.Heading, b.Detail = clone.Owner, clone.Task, clone.Heading, clone.Detail
		}
	} else if v.State == "waiting_operator" && b.Owner == "admin" && b.Task == "review" {
		a.Category, due = "review_paused", &v.Deadline
	} else if b.Owner == "operator" && b.Task == "inspect" && overdueCheck(db, v, now) {
		a.Category, due = "observation_overdue", v.NextWake
		if v.State == "queued" {
			a.Category = "lock_overdue"
		}
	} else {
		return nil
	}
	a.Owner, a.Task, a.Change = b.Owner, b.Task, b.Change
	return &Item{Kind: KindAdvice, ID: "review-" + a.Category + "-" + a.RunID, Database: db,
		Title: b.Heading, Why: b.Detail, Risk: risk, CreatedAt: since, DueAt: due,
		Href: href("review", "db", db, "run", a.RunID), Source: "sage.review_investigation", Attention: a}
}

// A missing schedule or ordinary queued review is not a missed scheduled
// check. For locks require both the scoped refusal and the scheduler receipt.
func overdueCheck(db string, v *coordinator.View, now time.Time) bool {
	if v.Plan != nil || !v.Deadline.After(now) || v.NextWake == nil ||
		now.Sub(*v.NextWake) <= 15*time.Minute {
		return false
	}
	if v.State == "waiting_observation" {
		return true
	}
	p := v.Discovery.Pilot
	if v.State != "queued" || p == nil || !p.BlockedByLock() || !p.AdvisoryOnly ||
		p.Database != db || p.RunID != v.RunID {
		return false
	}
	for _, s := range v.Stages {
		if s.Name == "lock_recheck" && s.State == "done" {
			return true
		}
	}
	return false
}

// Isolate the clone stages to recognize the second task even when the
// actual handoff puts a production rollback first. The canonical builder
// decides custody, including live provider grace, refusal and stale results.
func cloneResponsibility(db string, v *coordinator.View, now time.Time) (handoff.Brief, string) {
	c := &coordinator.View{RunID: v.RunID, State: v.State, Revision: v.Revision}
	var requested, result int64
	var receipt struct {
		ID int64 `json:"receipt_id"`
	}
	for _, s := range v.Stages {
		switch {
		case s.Name == "experiment_requested" && s.State == "done":
			requested = s.Attempt
		case s.Name == "experiment" && s.State != "skipped":
			result = s.Attempt
			if err := json.Unmarshal(s.Output, &receipt); err != nil {
				receipt.ID = 0
			}
		default:
			continue
		}
		c.Stages = append(c.Stages, s)
	}
	if len(c.Stages) == 0 {
		return handoff.Brief{}, ""
	}
	if result < requested {
		receipt.ID = 0
	}
	return handoff.Build(db, c, now), attentionID(receipt.ID)
}
