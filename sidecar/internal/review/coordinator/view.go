package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/review/bridge"
)

type CollectionView struct {
	ID            string     `json:"id"`
	State         string     `json:"state"`
	ObservedHours int        `json:"observed_hours"`
	ObservedUntil *time.Time `json:"observed_until,omitempty"`
	Source        string     `json:"source"`
	Policy        string     `json:"policy"`
}

type ObservationView struct {
	Collection    *CollectionView `json:"collection,omitempty"`
	LastError     string          `json:"last_error,omitempty"`
	Profile       string          `json:"profile"`
	Target        string          `json:"target"`
	RequiredHours int             `json:"required_hours"`
	State         string          `json:"state"`
	StartedAt     time.Time       `json:"started_at"`
	ExpiresAt     time.Time       `json:"expires_at"`
	Evidence      Discovery       `json:"evidence"`
}

type Usage struct {
	Runs         int      `json:"runs"`
	PricedRuns   int      `json:"priced_runs"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CostUSD      *float64 `json:"cost_usd"`
}

type View struct {
	// Audit records may outlive a role or assignment. An unbound historical
	// record cannot authorize new telemetry reads in another partition.
	HistoryID       int              `json:"-"`
	Plan            *bridge.Link     `json:"plan,omitempty"`
	Usage           Usage            `json:"usage"`
	Observation     *ObservationView `json:"observation,omitempty"`
	RunID           int64            `json:"run_id"`
	RunIDText       string           `json:"run_id_text,omitempty"`
	State           string           `json:"state"`
	Revision        int64            `json:"revision"`
	Objective       string           `json:"objective"`
	Reason          string           `json:"reason"`
	Deadline        time.Time        `json:"deadline"`
	NextWake        *time.Time       `json:"next_wake,omitempty"`
	Pack            string           `json:"pack_hash,omitempty"`
	RemainingCalls  int              `json:"remaining_calls"`
	RemainingTokens int              `json:"remaining_tokens"`
	Discovery       Discovery        `json:"discovery"`
	Stages          []Stage          `json:"stages"`
	Report          json.RawMessage  `json:"report"`
}

// Ref addresses the persisted attempt, including after another leader
// takes over. ElapsedMS is wall time, not model usage or database CPU.
type Stage struct {
	Ref        string          `json:"ref"`
	Attempt    int64           `json:"attempt"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt time.Time       `json:"finished_at"`
	ElapsedMS  int64           `json:"elapsed_ms"`
	Name       string          `json:"name"`
	State      string          `json:"state"`
	Reason     string          `json:"reason,omitempty"`
	Output     json.RawMessage `json:"output"`
}

type Discovery struct {
	Planner      *Planner   `json:"planner,omitempty"`
	Contrast     *Contrast  `json:"contrast,omitempty"`
	Source       string     `json:"source,omitempty"`
	PriorCalls   int64      `json:"prior_calls,omitempty"`
	PriorExecMS  float64    `json:"prior_exec_ms,omitempty"`
	RecentExecMS *float64   `json:"recent_exec_ms,omitempty"`
	PriorPairs   int64      `json:"prior_pairs,omitempty"`
	RecentPairs  int64      `json:"recent_pairs,omitempty"`
	Pilot        *Pilot     `json:"pilot,omitempty"`
	QueryID      string     `json:"query_id,omitempty"`
	Calls        int64      `json:"calls,omitempty"`
	Ratio        float64    `json:"ratio,omitempty"`
	From         *time.Time `json:"from,omitempty"`
	To           *time.Time `json:"to,omitempty"`
	Formula      string     `json:"formula,omitempty"`
	Alternative  string     `json:"alternative,omitempty"`
	Followup     string     `json:"followup,omitempty"`
}

// Latest prioritizes the active investigation. An overlapping grade's
// inconclusive receipt stays addressable by ID without hiding the controls
// needed to cancel or resume the active observation.
func Latest(ctx context.Context, p *pgxpool.Pool, db string) (*View, error) {
	return readView(ctx, p, db, nil)
}

// ByID reads one scoped investigation and its own proposal, even after
// another investigation starts. A missing or out-of-scope run returns nil.
func ByID(ctx context.Context, p *pgxpool.Pool, db string, id int64) (*View, error) {
	if id < 1 {
		return nil, errors.New("a positive investigation ID is required")
	}
	return readView(ctx, p, db, &id)
}

func readView(ctx context.Context, p *pgxpool.Pool, db string, id *int64) (*View, error) {
	if p == nil || db == "" {
		return nil, errors.New("reading an investigation requires a monitored database")
	}
	var v View
	err := p.QueryRow(ctx, `/* pg_sage */ SELECT run_id,state,revision,objective,reason,
  deadline,next_wake,pack_hash,remaining_calls,remaining_tokens,discovery,report,
  CASE WHEN `+targetBinding+` THEN i.history_id ELSE -2 END,
  (SELECT jsonb_build_object('runs',count(*),'priced_runs',count(cost_usd),
   'input_tokens',coalesce(sum(tokens_in),0),'output_tokens',coalesce(sum(tokens_out),0),
   'cost_usd',CASE WHEN count(cost_usd)=count(*) THEN sum(cost_usd) END)
   FROM sage.review_model_run m WHERE m.run_id=i.run_id),
  (SELECT to_jsonb(o)||jsonb_build_object('collection',(
    SELECT jsonb_build_object('id',c.origin_run_id::text,'source',c.source,'policy',c.policy,
      'observed_hours',c.observed_hours,'observed_until',c.observed_until,
      'state',CASE WHEN c.state='collecting' AND c.expires_at<=now() THEN 'expired'
        ELSE c.state END)
    FROM sage.review_collection c WHERE c.origin_run_id=o.collection_id AND c.database_name=$1))
   FROM sage.review_observation o WHERE o.run_id=i.run_id),
  COALESCE((SELECT jsonb_agg(s ORDER BY s.started_at,s.finished_at,s.name) FROM (
   SELECT DISTINCT ON(stage) stage AS name,state,reason,output,attempt,started_at,finished_at,
    'review/'||run_id||'/'||attempt||'/'||stage AS ref,
    greatest(0,floor(extract(epoch FROM (finished_at-started_at))*1000))::bigint AS elapsed_ms
   FROM sage.review_stage_run
   WHERE run_id=i.run_id ORDER BY stage,attempt DESC) s),'[]')
  FROM sage.review_investigation i WHERE i.database_name=$1
  AND ($2::bigint IS NULL OR i.run_id=$2)
  AND EXISTS (SELECT FROM sage.review_run r WHERE r.id=i.run_id AND r.database_name=$1)
  ORDER BY (i.state IN `+activeReview+`) DESC,i.run_id DESC LIMIT 1`,
		db, id, (&Coordinator{Pool: p}).historyID()).Scan(
		&v.RunID, &v.State, &v.Revision, &v.Objective, &v.Reason, &v.Deadline, &v.NextWake,
		&v.Pack, &v.RemainingCalls, &v.RemainingTokens,
		&v.Discovery, &v.Report, &v.HistoryID, &v.Usage, &v.Observation, &v.Stages)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if v.RunID > 1<<53-1 {
		v.RunIDText = strconv.FormatInt(v.RunID, 10)
	}
	v.Plan, err = bridge.Lookup(ctx, p, db, v.RunID)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

var ErrTransition = errors.New("review is not available for this transition")

// Control fences any running owner on pause. Resume schedules fresh reads
// through the leader. An operator cannot declare an observation complete.
func Control(ctx context.Context, p *pgxpool.Pool, db string, id int64, action string) error {
	if p == nil || id < 1 || db == "" ||
		(action != "cancel" && action != "resume" && action != "pause") {
		return ErrTransition
	}
	var changed bool
	err := p.QueryRow(ctx, `/* pg_sage */ WITH changed AS (
  UPDATE sage.review_investigation SET
   state=CASE WHEN $3='cancel' THEN 'cancelled' WHEN $3='pause' THEN 'waiting_operator'
     WHEN state='waiting_operator' THEN 'queued' ELSE state END,
   revision=revision+1,lease_until=now(),updated_at=now(),
   reason=CASE WHEN $3='cancel' THEN 'cancelled by operator'
     WHEN $3='pause' THEN 'paused by operator, resume to recheck evidence'
     ELSE 'evidence recheck requested' END,
   next_wake=CASE WHEN $3='resume' THEN now() END
  WHERE database_name=$1 AND run_id=$2 AND state IN `+activeReview+`
   AND ($3='cancel' OR (deadline>now() AND (
      ($3='pause' AND state<>'waiting_operator')
      OR ($3='resume' AND state IN ('waiting_operator','waiting_observation')))))
  RETURNING run_id
 ), stopped AS (
  UPDATE sage.review_observation SET state='cancelled'
   WHERE $3='cancel' AND run_id IN (SELECT run_id FROM changed)
   RETURNING collection_id
 ), retired AS (
  UPDATE sage.review_collection SET state='cancelled'
   WHERE origin_run_id IN (SELECT collection_id FROM stopped)
    AND database_name=$1 AND state='collecting'
 ) SELECT EXISTS(SELECT 1 FROM changed)`, db, id, action).Scan(&changed)
	if err != nil {
		return err
	}
	if !changed {
		return ErrTransition
	}
	return nil
}
