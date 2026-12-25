package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// A deployment can outlast the first read. Hand one bounded retry to the
// ordinary leader, under the same policy, evidence, lease and remaining budget.
// The existing report is immutable. No further model or clone call is needed.
func (e *episode) waitForLock(ctx context.Context) (bool, error) {
	p := e.Discovery.Pilot
	if !e.Config.Review.ProposalsAllowed() || e.Calls < 2 || p == nil ||
		!p.BlockedByLock() || !p.Conflict.Matches(p) {
		return false, nil
	}
	tag, err := e.Pool.Exec(ctx, `/* pg_sage */ WITH queued AS (
 UPDATE sage.review_investigation i
 SET state='queued',next_wake=now()+interval '5 minutes',lease_until=now(),
     reason='one pending lock recheck',updated_at=now()
 WHERE `+owns+` AND remaining_calls>=2 AND deadline>now()+interval '5 minutes'
 AND pack_hash<>'' AND report<>'{}'::jsonb
 AND EXISTS(SELECT FROM sage.review_run r WHERE r.id=i.run_id AND r.status='done')
 AND NOT EXISTS(SELECT FROM sage.review_stage_run s
   WHERE s.run_id=i.run_id AND s.stage='lock_recheck')
 RETURNING run_id,discovery->'pilot'->'conflict' AS target
 )
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT run_id,'lock_recheck',$3,$2,'done',
   'One fresh measurement and lock check scheduled. Approval remains separate.',target,now()
 FROM queued`, e.RunID, e.Owner, e.Revision, e.Database)
	if err != nil {
		return false, fmt.Errorf("queue one lock check: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// A restart may happen between reading the target and settling. Always
// compare against the original blocked discovery, never a later attempt.
func (e *episode) lockRequest(ctx context.Context) (*Discovery, error) {
	if e.Revision < 2 {
		return nil, nil
	}
	var original []byte
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ SELECT COALESCE(d.output,'{}'::jsonb)
 FROM sage.review_stage_run r LEFT JOIN sage.review_stage_run d ON r.run_id=d.run_id
  AND r.attempt=d.attempt AND d.stage='discovery' AND d.state='done'
  AND d.output->'pilot'->'conflict'=r.output AND d.owner=r.owner AND r.state='done'
  AND NOT EXISTS(SELECT FROM sage.review_stage_run x
   WHERE x.run_id=r.run_id AND x.stage='lock_started')
 WHERE r.run_id=$1 AND r.stage='lock_recheck' ORDER BY r.attempt LIMIT 1`, e.RunID).
		Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		if p := e.Discovery.Pilot; p != nil && p.Conflict != nil {
			return &Discovery{}, nil
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read first blocked discovery: %w", err)
	}
	var d Discovery
	if err = json.Unmarshal(original, &d); err != nil {
		return nil, fmt.Errorf("decode first blocked discovery: %w", err)
	}
	return &d, nil
}

func sameBlockedSample(old *Discovery, current Discovery) bool {
	return old.QueryID == current.QueryID && old.Source == current.Source &&
		old.From != nil && current.From != nil && old.From.Equal(*current.From) &&
		old.To != nil && current.To != nil && old.To.Equal(*current.To) &&
		old.Calls == current.Calls && old.PriorCalls == current.PriorCalls &&
		old.PriorExecMS == current.PriorExecMS && old.Ratio == current.Ratio &&
		old.PriorPairs == current.PriorPairs && old.RecentPairs == current.RecentPairs &&
		old.RecentExecMS != nil && current.RecentExecMS != nil &&
		*old.RecentExecMS == *current.RecentExecMS && old.Contrast != nil &&
		current.Contrast != nil && *old.Contrast == *current.Contrast
}

func (e *episode) recheckLock(ctx context.Context, original *Discovery) (string, string, error) {
	start := time.Now()
	e.Phase = "lock recheck"
	e.Discovery = Discovery{}
	old := original.Pilot
	if old == nil || !old.BlockedByLock() || !old.Conflict.Matches(old) ||
		old.RunID != e.RunID || old.Database != e.Database || !e.Config.Review.ProposalsAllowed() ||
		e.Pack == "" || string(e.Report) == "{}" {
		return e.invalidRecheck(ctx, start)
	}
	// Commit the one-shot marker before either read. A leadership change
	// can lose the check, but cannot spend another allowance or reopen it.
	if err := e.stage(ctx, start, "lock_started", "done", "one recheck started", nil); err != nil {
		return "", "", err
	}
	if err := e.reserve(ctx, 1, 0); err != nil {
		return "", "", err
	}
	d, err := queryChange(ctx, histstore.Resolve(e.Pool))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !sameBlockedSample(original, d) {
		return e.invalidRecheck(ctx, start)
	}
	if err != nil {
		return "", "", fmt.Errorf("refresh blocked query measurement: %w", err)
	}
	e.Discovery = d
	current, err := e.pilot(ctx)
	if err != nil {
		return "", "", err
	}
	if current.DatabaseOID != old.DatabaseOID || !old.Conflict.Matches(&current) {
		return e.invalidRecheck(ctx, start)
	}
	e.Discovery.Pilot = &current
	err = e.stage(ctx, start, "discovery", "done", "fresh lock check", e.Discovery)
	return "concluded", current.Decision, err
}

func (e *episode) invalidRecheck(ctx context.Context, start time.Time) (string, string, error) {
	const reason = "The evidence or target changed before the lock check. Get a fresh review."
	err := e.stage(ctx, start, "lock_result", "partial", reason,
		map[string]string{"status": "changed"})
	return "inconclusive", reason, err
}
