package changeplan

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/histstore"
)

const reviewPrefix = "review-pilot:"

func (p Plan) reviewPilot() bool {
	return strings.HasPrefix(p.OriginRef, reviewPrefix) || strings.HasPrefix(p.CreatedBy, reviewPrefix)
}

// No caller can submit SQL, findings, a hash or a decision here. Acquire the
// existing review decision row before checking idempotency. Duplicate requests
// return the same plan, including a rejected, voided or completed one.
func (s *Store) ProposeReview(ctx context.Context, database string, runID int64) (int64, error) {
	if s == nil || !s.reviewPilot || s.pool == nil || database == "" || runID <= 0 ||
		(s.reviewScope != "" && s.reviewScope != database) {
		return 0, fmt.Errorf("%w: review pilot disabled or missing scope", ErrInvalid)
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	var id int64
	var created bool
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `/* pg_sage */ SELECT coalesce(rp.plan_id,0)
 FROM sage.review_plan rp JOIN sage.review_investigation i ON i.run_id=rp.run_id
 WHERE rp.run_id=$1 AND i.database_name=$2
 FOR UPDATE OF rp`, runID, database).Scan(&id)
		if err != nil {
			return fmt.Errorf("lock the scoped review decision: %w", err)
		}
		if id != 0 {
			return nil
		}
		r, err := s.reviewReceipt(ctx, tx, database, runID, false)
		if err != nil || r == nil {
			return err
		}
		if r.locked {
			return errReviewBusy
		}
		if err = r.reserve(ctx, tx); err != nil {
			return err
		}
		p, err := s.deriveReview(ctx, tx, r, "")
		if err != nil {
			return err
		}
		id, err = s.insertNew(ctx, tx, p)
		if err != nil {
			return err
		}
		created = true
		return r.link(ctx, tx, p, id)
	})
	if err != nil {
		return 0, fmt.Errorf("propose review %d: %w", runID, err)
	}
	if created {
		p, err := s.Get(ctx, id)
		if err != nil {
			return 0, err
		}
		s.notifyProposed(ctx, p)
	}
	return id, nil
}

// Serialize concurrent reviews of the same finding. A fresh run must not
// erase a human refusal, authorize a retry or compete with an active action.
func (r *reviewReceipt) reserve(ctx context.Context, tx pgx.Tx) error {
	var id int64
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT id FROM sage.findings
 WHERE id=$1 AND status='open' AND acted_on_at IS NULL AND resolved_at IS NULL
 AND recommended_sql=$2 AND rollback_sql=$3 FOR UPDATE`, r.Finding,
		r.Measurement.Pilot.Proposal.SQL, r.Measurement.Pilot.Proposal.RollbackSQL).Scan(&id)
	if err != nil {
		return fmt.Errorf("reserve the reviewed finding: %w", err)
	}
	var blocked bool
	err = tx.QueryRow(ctx, `/* pg_sage */ SELECT
 EXISTS(SELECT FROM sage.plan_step st JOIN sage.plan p ON p.id=st.plan_id
 WHERE st.finding_id=$1 AND p.status NOT IN ('draft','voided'))
 OR EXISTS(SELECT FROM sage.action_queue q WHERE q.finding_id=$1
 AND q.status<>'expired')`, id).Scan(&blocked)
	if err != nil {
		return err
	}
	if blocked {
		return errors.New("finding already has a plan or queue decision")
	}
	return nil
}

func (r *reviewReceipt) plan(hash string) Plan {
	pilot := r.Measurement.Pilot
	a := pilot.Proposal
	step := Step{Ordinal: 1, Kind: KindAction, ActionType: "create_index_concurrently",
		ProposedSQL: a.SQL, RollbackSQL: a.RollbackSQL, FindingID: &r.Finding,
		EvidenceIDs: []string{"schema/table/" + a.Target}, TargetQueryIDs: []int64{r.Query},
		Metric: MetricTimePerCall, ExpectedDirection: DirectionDown, ExpectedSource: SourceNone,
		Guardrails:      []Guardrail{{Metric: MetricBlocksPerCall, MaxRegressPct: 10}},
		MinEvidence:     MinEvidence{MinCalls: 30, MinSamples: a.WatchSamples()},
		DeadlineMinutes: 60,
		OnUnverifiable:  ActionHaltAsk,
	}.WithDefaults()
	p := Plan{Status: StatusProposed, Origin: OriginGenerator,
		Goal:      "Reduce mean duration for query " + pilot.QueryID + " on " + a.Target,
		CreatedBy: reviewPrefix + hash, OriginRef: fmt.Sprintf("%s%d", reviewPrefix, r.Run),
		PackHash: r.Pack, Scope: Scope{Objects: []string{a.Target}, QueryIDs: []int64{r.Query}},
		Steps: []Step{step}}
	if r.HistoryID > 0 {
		p.DatabaseID = &r.HistoryID
	}
	p.PlanHash = PlanHash(p)
	return p
}

// Reconstruct only the exact current or historical signed plan. A legacy
// approval still needs all 30 samples. The full hash and attribution are
// checked separately in reviewProof before the plan can proceed.
func (r *reviewReceipt) approvedPlan(binding, approvedHash string) Plan {
	p := r.plan(binding)
	if approvedHash != "" && p.PlanHash != approvedHash {
		p.Steps[0].MinEvidence.MinSamples = 30
		p.PlanHash = PlanHash(p)
	}
	return p
}

func (s *Store) deriveReview(ctx context.Context, tx pgx.Tx, r *reviewReceipt,
	approvedHash string) (Plan, error) {
	hash, err := r.digest()
	if err != nil {
		return Plan{}, err
	}
	p := r.approvedPlan(hash, approvedHash)
	h := histstore.Resolve(s.pool)
	if !h.Scoped() {
		h = h.WithDB(tx)
	}
	resolver := NewDBResolver(tx, h)
	if err = checkResult(Validate(ctx, p, resolver)); err != nil {
		return Plan{}, err
	}
	pack, err := resolver.pack(ctx, r.Pack)
	if err != nil {
		return Plan{}, err
	}
	header, err := pack.Header()
	if err != nil || header.Database != r.Measurement.Pilot.Database ||
		pack.ContentSHA256 != r.Pack || !header.Window.To.Equal(r.Measurement.To) {
		return Plan{}, errors.New("the approved evidence pack does not cover the discovery")
	}
	return p, nil
}

const attachReview = `/* pg_sage */ WITH binding AS (
 INSERT INTO sage.review_proposal(run_id,plan_id,database_name,revision,binding_hash,
 plan_hash,finding_id,expires_at,physical_database,database_oid)
 SELECT $1::bigint,$2::bigint,$3,$4,$5,$6,$7,$8,$13,$14 WHERE $8>clock_timestamp()
 RETURNING run_id,plan_id,plan_hash
 ), attribution AS (
 INSERT INTO sage.plan_step_origin(step_id,plan_id,run_id,origin,origin_ref,evidence_ids,
 prediction,measurement)
 SELECT st.id,b.plan_id,b.run_id,'generator',$9,$10,$11,$12
 FROM binding b JOIN sage.plan_step st ON st.plan_id=b.plan_id WHERE st.ordinal=1
 RETURNING plan_id,run_id
 )
 UPDATE sage.review_plan rp SET plan_id=a.plan_id,plan_hash=$6,generator_steps=1,
 message='Pending independent human approval of the reviewed index.'
 FROM attribution a WHERE rp.run_id=a.run_id AND rp.plan_id IS NULL AND rp.plan_hash IS NULL`

func (r *reviewReceipt) citations(step Step) []string {
	ids := append([]string{}, r.Measurement.Pilot.EvidenceIDs...)
	return append(ids, step.EvidenceIDs...)
}

func (r *reviewReceipt) link(ctx context.Context, tx pgx.Tx, p Plan, id int64) error {
	a := r.Measurement.Pilot
	citations := r.citations(p.Steps[0])
	prediction, err := planJSON(a.Proposal)
	if err != nil {
		return fmt.Errorf("encode review prediction: %w", err)
	}
	measurement, err := planJSON(p.Steps[0])
	if err != nil {
		return fmt.Errorf("encode review measurement: %w", err)
	}
	tag, err := tx.Exec(ctx, attachReview, r.Run, id, a.Database, a.Revision,
		strings.TrimPrefix(p.CreatedBy, reviewPrefix), p.PlanHash, r.Finding, r.Expires,
		p.OriginRef, citations, prediction, measurement, a.PhysicalDatabase, a.DatabaseOID)
	if err != nil {
		return fmt.Errorf("link proposal to review and evidence: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("review decision expired or replaced")
	}
	return nil
}
