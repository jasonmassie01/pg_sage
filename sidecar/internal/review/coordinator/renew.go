package coordinator

import (
	"context"
	"encoding/json"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
)

func (e *episode) needsDecisionPack() bool {
	d := e.Discovery
	return d.Pilot != nil && d.Pilot.Proposal != nil && d.To != nil &&
		e.Config.Review.ProposalsAllowed()
}

func (e *episode) refreshPilot(ctx context.Context) error {
	var current bool
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ SELECT window_end=$4
  FROM sage.review_run WHERE id=$1 AND database_name=$2 AND pack_hash=$3`,
		e.RunID, e.Database, e.Pack, *e.Discovery.To).Scan(&current)
	if err != nil || current {
		return err
	}
	_, err = e.capturePack(ctx, e.Discovery.To.UTC())
	return err
}

// The original advisory report and model requests are immutable. Rebind only
// the decision evidence and record both digests under the same owner fence.
func (e *episode) bindRefresh(ctx context.Context, p *workpack.Pack, start time.Time) error {
	raw, err := json.Marshal(map[string]any{"previous": e.Pack, "current": p.ContentSHA256,
		"completeness": p.Manifest.Completeness})
	if err != nil {
		return err
	}
	tag, err := e.Pool.Exec(ctx, `/* pg_sage */ WITH locked AS (
  SELECT run_id FROM sage.review_investigation WHERE `+owns+` AND pack_hash=$5 FOR UPDATE
 ), bound AS (
  UPDATE sage.review_run SET pack_hash=$6,window_start=$7,window_end=$8
  WHERE id IN (SELECT run_id FROM locked) AND pack_hash=$5 AND database_name=$4
  RETURNING id
 ), refreshed AS (
  UPDATE sage.review_investigation SET pack_hash=$6,updated_at=now()
  WHERE run_id IN (SELECT id FROM bound) RETURNING run_id
 )
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT run_id,'pack_refresh',$3,$2,'done',
 'Refreshed decision evidence. Earlier advice retains its original window.',$9,$10
 FROM refreshed`, e.RunID, e.Owner, e.Revision, e.Database, e.Pack, p.ContentSHA256,
		p.Window.From, p.Window.To, string(raw), start)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrFence
	}
	e.Pack = p.ContentSHA256
	return nil
}
