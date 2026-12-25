package changeplan

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
)

// This is the numeric part of the persisted discovery, independent of the
// coordinator and any optional narrative. Query IDs stay exact signed integers.
type reviewMeasurement struct {
	Source      string          `json:"source"`
	Query       string          `json:"query_id"`
	Calls       int64           `json:"calls"`
	PriorCalls  int64           `json:"prior_calls"`
	PriorMS     float64         `json:"prior_exec_ms"`
	RecentMS    float64         `json:"recent_exec_ms"`
	PriorPairs  int64           `json:"prior_pairs"`
	RecentPairs int64           `json:"recent_pairs"`
	Ratio       float64         `json:"ratio"`
	From        time.Time       `json:"from"`
	To          time.Time       `json:"to"`
	Pilot       *evidence.Pilot `json:"pilot"`
}

// Changes to the evidence, the observed database or the recommendation
// invalidate the human decision. Runtime timestamps and state do not.
type reviewReceipt struct {
	OID                          uint32
	HistoryID                    int
	Run, Attempt, Finding, Query int64
	Pack                         string
	Measurement                  reviewMeasurement
	Expires                      time.Time
	Head                         recommendationPin
	locked                       bool // transient observation, excluded from the signed digest
}

type recommendationPin struct {
	ID       int64
	Revision int
	Hash     string
}

func (r reviewReceipt) digest() (string, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

// Accept the final discovery from the fenced attempt only. A resumed review
// can reuse a completed pack and decision, never a previous discovery.
const readReceipt = `/* pg_sage */ SELECT r.status,db.oid,i.revision,i.pack_hash,i.discovery,
 least(i.deadline,i.updated_at+interval '1 hour',s.finished_at+interval '1 hour')
 FROM sage.review_investigation i
 JOIN pg_catalog.pg_database db ON db.datname=current_database()
 JOIN sage.review_run r ON r.id=i.run_id AND r.database_name=i.database_name
 JOIN sage.review_stage_run s ON s.run_id=r.id AND s.stage='discovery' AND s.state='done'
  AND s.attempt=i.revision AND s.owner=i.owner AND s.output=i.discovery
 WHERE i.run_id=$2 AND i.database_name=$1
  AND i.state='concluded' AND i.objective='query_regression' AND i.actor='sage-review/v1'
  AND r.status IN ('done','partial') AND r.kind='review' AND r.pack_hash=i.pack_hash
  AND i.deadline>clock_timestamp() AND i.updated_at<=clock_timestamp()
  AND s.finished_at<=i.updated_at AND s.finished_at>clock_timestamp()-interval '1 hour'
  AND (SELECT count(DISTINCT stage) FROM sage.review_stage_run
    WHERE run_id=i.run_id AND stage IN ('grade','pack','decision') AND state='done')=3
  AND NOT EXISTS(SELECT FROM sage.review_investigation newer
    WHERE newer.database_name=i.database_name AND newer.run_id>i.run_id)`

func (s *Store) reviewReceipt(ctx context.Context, tx pgx.Tx, database string,
	run int64, claimed bool) (*reviewReceipt, error) {
	h := histstore.Resolve(s.pool)
	if !h.Scoped() {
		h = h.WithDB(tx)
	}
	r := &reviewReceipt{Run: run, HistoryID: h.DatabaseID()}
	var grade string
	err := tx.QueryRow(ctx, readReceipt, database, run).Scan(&grade, &r.OID, &r.Attempt, &r.Pack,
		&r.Measurement, &r.Expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("no fresh concluded discovery and decision for this review")
	}
	if err != nil {
		return nil, fmt.Errorf("read review receipt: %w", err)
	}
	r.Expires = r.Expires.UTC()
	d := r.Measurement
	if d.Pilot == nil || d.Pilot.Proposal == nil {
		return nil, nil
	}
	if grade != "done" {
		return nil, errors.New("partial rubric evidence keeps this review advisory")
	}
	if err = r.checkHours(ctx, h); err != nil {
		return nil, err
	}
	live, err := evidence.Recheck(ctx, tx, database, run, r.Attempt, d.Query,
		d.Calls, d.Ratio, d.From, d.To, d.Pilot.Revision)
	r.locked = errors.Is(err, evidence.ErrTargetBusy)
	if err != nil && !r.locked {
		return nil, fmt.Errorf("recheck the index and its findings: %w", err)
	}
	if live.Proposal == nil {
		// Build derives this explanation locally from live findings and catalog locks.
		return nil, fmt.Errorf("review preconditions changed: %s", live.Decision)
	}
	if !reflect.DeepEqual(*d.Pilot, live) {
		return nil, errors.New("review findings, operation, target or keys changed")
	}
	r.Finding, err = strconv.ParseInt(live.Proposal.FindingID, 10, 64)
	if err != nil || r.Finding < 1 {
		return nil, errors.New("invalid review finding identity")
	}
	if err = r.pinRecommendation(ctx, tx, claimed); err != nil {
		return nil, err
	}
	return r, nil
}

// Compare the two original completed buckets, including both denominators,
// sample counts and reset markers. A new hour never silently moves the window.
const checkHours = `/* pg_sage */ SELECT EXISTS(
 SELECT FROM sage.query_rollup_hourly n JOIN sage.query_rollup_hourly b
 ON n.queryid=b.queryid AND n.hour=b.hour+interval '1 hour'
 WHERE {db:n} AND {db:b} AND n.queryid=$1 AND b.hour=$2
 AND n.hour+interval '1 hour'=$3 AND $3<=clock_timestamp()
 AND $3>clock_timestamp()-interval '90 minutes'
 AND NOT n.epoch_break AND NOT b.epoch_break
 AND n.calls=$4 AND b.calls=$5 AND n.pairs=$6 AND b.pairs=$7
 AND n.exec_ms=$8 AND b.exec_ms=$9 AND n.exec_ms<'Infinity'::float8 AND b.exec_ms>0
 AND ((n.exec_ms/n.calls)/(b.exec_ms/b.calls))::float8=$10)`

func (r *reviewReceipt) checkHours(ctx context.Context, h histstore.Store) error {
	d := r.Measurement
	q, err := strconv.ParseInt(d.Query, 10, 64)
	if err != nil || q == 0 || strconv.FormatInt(q, 10) != d.Query ||
		d.Source != "sage.query_rollup_hourly" ||
		d.To.Sub(d.From) != 2*time.Hour || !d.To.Equal(d.To.Truncate(time.Hour)) ||
		d.Ratio < 2 || d.Calls < 10 || d.PriorCalls < 10 || d.PriorPairs < 1 || d.RecentPairs < 1 {
		return errors.New("invalid query identity or unsupported measurement window")
	}
	var ok bool
	err = h.QueryRow(ctx, checkHours, q, d.From, d.To, d.Calls, d.PriorCalls, d.RecentPairs,
		d.PriorPairs,
		d.RecentMS, d.PriorMS, d.Ratio).Scan(&ok)
	if err != nil {
		return reviewReadFailed("verify the review measurements", err)
	}
	if !ok {
		return errors.New("review measurement window expired, changed or reset")
	}
	r.Query = q
	if limit := d.To.UTC().Add(90 * time.Minute); limit.Before(r.Expires) {
		r.Expires = limit
	}
	return nil
}

const readHead = `/* pg_sage */ SELECT r.id,r.revision,r.content_hash,r.state,r.target,
 coalesce(r.database_name=$4 AND r.category='missing_index'
 AND v.content_hash=r.content_hash AND v.forward_sql=$2 AND v.inverse_sql=$3
 AND f.object_identifier=r.target AND (r.state<>'applying' OR
  (r.lease_until>clock_timestamp() AND r.approved_hash=r.content_hash
    AND r.approved_revision=r.revision)),false)
 FROM sage.recommendation r JOIN sage.findings f ON f.id=r.finding_id
 LEFT JOIN sage.recommendation_revision v ON v.recommendation_id=r.id AND v.revision=r.revision
 WHERE r.finding_id=$1 ORDER BY r.id DESC LIMIT 1`

// A legacy finding has no recommendation. Once a head exists, never fall
// back to that legacy route on mismatch, loss, supersession or refusal.
func (r *reviewReceipt) pinRecommendation(ctx context.Context, tx pgx.Tx, claimed bool) error {
	p := r.Measurement.Pilot
	a := p.Proposal
	h := &r.Head
	var target, state string
	var ok bool
	err := tx.QueryRow(ctx, readHead, r.Finding, a.SQL, a.RollbackSQL, p.Database).
		Scan(&h.ID, &h.Revision, &h.Hash, &state, &target, &ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the review recommendation: %w", err)
	}
	req := recommendation.Proposal{DatabaseName: p.Database, Category: "missing_index",
		Target: target, ForwardSQL: a.SQL, InverseSQL: a.RollbackSQL}
	if !ok || h.Hash != recommendation.ContentHash(req) || (!claimed && state != "proposed") ||
		(claimed && state != "applying") {
		return errors.New("the live recommendation is ineligible or changed")
	}
	return nil
}
