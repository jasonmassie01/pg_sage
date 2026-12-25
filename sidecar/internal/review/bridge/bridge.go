// Package bridge submits only a completed, independently validated pilot receipt.
// Creation grants no authority. Approval and all effects belong to changeplan.
package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Link projects the authoritative decision and watch without copying their state.
type Link struct {
	Expired       bool            `json:"expired"`
	PlanID        int64           `json:"plan_id"`
	PlanHash      string          `json:"plan_hash"`
	Revision      string          `json:"revision"`
	Status        string          `json:"status"`
	ExpiresAt     time.Time       `json:"expires_at"`
	WatchUntil    *time.Time      `json:"watch_until,omitempty"`
	ExecutedAt    *time.Time      `json:"executed_at,omitempty"`
	RolledBackAt  *time.Time      `json:"rolled_back_at,omitempty"`
	ActionOutcome string          `json:"action_outcome,omitempty"`
	StepID        int64           `json:"step_id"`
	StepState     string          `json:"step_state"`
	QueueID       *int64          `json:"queue_id,omitempty"`
	ActionID      *int64          `json:"action_id,omitempty"`
	Verdict       string          `json:"verdict,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	Detail        string          `json:"detail,omitempty"`
	Recovery      string          `json:"recovery"`
	Measurement   json.RawMessage `json:"measurement,omitempty"`
}

var errScope = errors.New("review proposal requires a monitored database and positive review ID")

func Propose(ctx context.Context, pool *pgxpool.Pool, database string, runID int64,
	enabled bool) (*Link, error) {
	if !enabled {
		return nil, nil
	}
	if pool == nil || database == "" || runID <= 0 {
		return nil, errScope
	}
	s := changeplan.NewStore(pool).WithReviewPilot(enabled)
	id, err := s.ProposeReview(ctx, database, runID)
	if err != nil || id == 0 {
		return nil, err
	}
	l, err := Lookup(ctx, pool, database, runID)
	if err == nil && (l == nil || l.PlanID != id) {
		return nil, errors.New("review proposal no longer matches its plan")
	}
	return l, err
}

const linkSQL = `/* pg_sage */ SELECT b.plan_id,b.plan_hash,b.revision,p.status,b.expires_at,
 b.expires_at<=clock_timestamp(),st.id,st.state,st.queue_id,a.id,coalesce(st.verdict,''),
 CASE WHEN r.run_id IS NULL THEN 'review_evidence_unavailable'
 ELSE coalesce(ev.detail->>'reason',nullif(st.state_reason,''),p.pause_reason,'') END,
 coalesce(ev.detail->>'detail',''),coalesce(o.prediction->>'recovery',''),
 (SELECT detail->'measurement' FROM sage.plan_event
  WHERE step_id=st.id AND plan_id=p.id AND plan_hash=b.plan_hash AND detail?'measurement'
  ORDER BY id DESC LIMIT 1),
 CASE WHEN a.id IS NOT NULL AND st.deadline_minutes>0
  THEN st.executed_at+make_interval(mins=>st.deadline_minutes) END,
 CASE WHEN a.id IS NOT NULL THEN st.executed_at END,
 CASE WHEN a.outcome IN ('rolled_back','reverted') THEN a.measured_at END,coalesce(a.outcome,''),
 b.physical_database=current_database() AND b.database_oid=
  (SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
 FROM sage.review_proposal b
 JOIN sage.plan p ON p.id=b.plan_id AND p.plan_hash=b.plan_hash
 LEFT JOIN sage.review_plan r ON r.run_id=b.run_id AND r.plan_id=p.id AND r.plan_hash=p.plan_hash
 JOIN sage.plan_step st ON st.plan_id=p.id AND st.ordinal=1 AND st.finding_id=b.finding_id
 LEFT JOIN sage.plan_step_origin o ON o.step_id=st.id AND o.plan_id=p.id
 LEFT JOIN sage.action_log a ON a.id=st.action_log_id AND a.finding_id=st.finding_id
  AND a.database_id IS NOT DISTINCT FROM p.database_id AND a.sql_executed=st.proposed_sql
 LEFT JOIN LATERAL (
  SELECT detail FROM sage.plan_event WHERE plan_id=p.id AND plan_hash=p.plan_hash
  ORDER BY id DESC LIMIT 1) ev ON true
 WHERE b.run_id=$2 AND b.database_name=$1`

func Lookup(ctx context.Context, pool *pgxpool.Pool, database string, runID int64) (*Link, error) {
	if pool == nil || database == "" || runID <= 0 {
		return nil, errScope
	}
	var l Link
	var identity bool
	err := pool.QueryRow(ctx, linkSQL, database, runID).Scan(&l.PlanID, &l.PlanHash, &l.Revision,
		&l.Status, &l.ExpiresAt, &l.Expired, &l.StepID, &l.StepState,
		&l.QueueID, &l.ActionID, &l.Verdict,
		&l.Reason, &l.Detail, &l.Recovery, &l.Measurement, &l.WatchUntil,
		&l.ExecutedAt, &l.RolledBackAt, &l.ActionOutcome, &identity)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !identity {
		return nil, errors.New("physical database mismatch on review proposal")
	}
	return &l, nil
}
