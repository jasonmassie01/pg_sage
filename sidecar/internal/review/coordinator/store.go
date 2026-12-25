// Package coordinator owns bounded Review investigations. It has no executor.
package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/experiment"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

var (
	ErrFence  = errors.New("review owner lost its claim")
	ErrBudget = errors.New("investigation exhausted its reserved budget")
)

type Coordinator struct {
	Experiment                         *experiment.Runner
	ExperimentReason                   string
	Pool                               *pgxpool.Pool
	Database, Owner, Platform, Version string
	Config                             *config.Config
	Model                              modelpass.Deps
	PseudonymKey                       []byte
}

type episode struct {
	*Coordinator
	ClaimedModel, Profile, Prompt, Phase string
	RunID, Revision                      int64
	Calls, Tokens                        int
	Pack                                 string
	Discovery                            Discovery
	ObservedUntil                        *time.Time
	Report                               json.RawMessage
	Grade                                *rubric.Grade
}

const createClaim = `/* pg_sage */
 INSERT INTO sage.review_investigation(run_id,database_name,owner,lease_until,deadline,
  remaining_calls,remaining_tokens,profile,model,prompt,state,reason,
  physical_database,database_oid,reviewer_oid,history_id)
 SELECT id,$1,$2,now()+make_interval(secs=>$3),now()+make_interval(days=>$5),
   $6,$7,$8,$9,$10,$11,$12,current_database(),(SELECT oid FROM pg_catalog.pg_database
    WHERE datname=current_database()),(SELECT oid FROM pg_catalog.pg_roles
    WHERE rolname=current_user),$13
 FROM sage.review_run WHERE database_name=$1 AND id=$4 AND kind='review'
 AND status IN ('done','partial') ON CONFLICT DO NOTHING
 RETURNING run_id,revision,remaining_calls,remaining_tokens,pack_hash,discovery,report,
  model,profile,prompt`

func (c *Coordinator) claim(ctx context.Context, id int64) (*episode, error) {
	if c == nil || c.Config == nil || c.Pool == nil || c.Database == "" || c.Owner == "" || id < 0 {
		return nil, errors.New("review requires a database, owner and run")
	}
	d := c.Config.Review.DeepReview
	if !d.Enabled || !c.Config.Review.Enabled {
		return nil, c.cancelDisabled(ctx)
	}
	if err := c.expireWork(ctx, c.Pool); err != nil {
		return nil, err
	}
	configured, current := c.Model, *c
	current.Model = c.Model.SelectModel()
	c = &current
	row := c.Pool.QueryRow(ctx, resumeClaim, c.Database, d.MaxDays, c.historyID(),
		c.Owner, d.MaxSeconds+30, d.MaxToolCalls, d.MaxTokens, id)
	ep, err := c.readClaim(row)
	if ep != nil {
		c.pinRoute(configured, ep.ClaimedModel, ep.Prompt)
	}
	if err == nil && ep == nil && id > 0 {
		row = c.Pool.QueryRow(ctx, createClaim, c.databaseArgs(id, d.MaxSeconds+30, false)...)
		return c.readClaim(row)
	}
	return ep, err
}

func (c *Coordinator) readClaim(row pgx.Row) (*episode, error) {
	ep := &episode{Coordinator: c}
	err := row.Scan(&ep.RunID, &ep.Revision, &ep.Calls, &ep.Tokens, &ep.Pack,
		&ep.Discovery, &ep.Report, &ep.ClaimedModel, &ep.Profile, &ep.Prompt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim review: %w", err)
	}
	return ep, nil
}

const owns = `run_id=$1 AND owner=$2 AND revision=$3 AND database_name=$4
 AND state='investigating' AND lease_until>now() AND deadline>now()`

func (e *episode) reserve(ctx context.Context, calls, tokens int) error {
	if calls < 0 || tokens < 0 {
		return ErrBudget
	}
	if calls > e.Calls || tokens > e.Tokens {
		return ErrBudget
	}
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ UPDATE sage.review_investigation
 SET remaining_calls=remaining_calls-$5,remaining_tokens=remaining_tokens-$6
 WHERE `+owns+` AND remaining_calls>=$5 AND remaining_tokens>=$6
 RETURNING remaining_calls,remaining_tokens`, e.RunID, e.Owner, e.Revision, e.Database,
		calls, tokens).Scan(&e.Calls, &e.Tokens)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFence
	}
	return err
}

func (e *episode) stage(ctx context.Context, start time.Time, name, state, why string,
	output any) error {
	return e.writeStage(ctx, e.Pool, start, name, state, why, output)
}

func (e *episode) writeStage(ctx context.Context, db reviewWriter, start time.Time,
	name, state, why string, output any) error {
	discovery, err := json.Marshal(e.Discovery)
	if err != nil {
		return fmt.Errorf("encode discovery for review stage %s: %w", name, err)
	}
	doc, err := json.Marshal(stageOutput(state, why, output))
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx, `/* pg_sage */ WITH current AS (
 UPDATE sage.review_investigation SET pack_hash=$5,updated_at=now(),discovery=$6,
 report=$7 WHERE `+owns+` RETURNING run_id)
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT run_id,$8,$3,$2,$9,$10,$11,$12 FROM current`, e.RunID, e.Owner, e.Revision,
		e.Database, e.Pack, string(discovery), string(e.Report), name, state, why,
		string(doc), start)
	if err != nil {
		return fmt.Errorf("record review stage %s: %w", name, err)
	}
	if tag.RowsAffected() != 1 {
		return ErrFence
	}
	return nil
}

func (e *episode) bindPack(ctx context.Context, hash string, start, end time.Time) error {
	tag, err := e.Pool.Exec(ctx, `/* pg_sage */ WITH current AS (
  SELECT run_id FROM sage.review_investigation WHERE `+owns+` FOR UPDATE)
  UPDATE sage.review_run SET pack_hash=$5,window_start=$6,window_end=$7
  WHERE database_name=$4 AND id IN (SELECT run_id FROM current)`,
		e.RunID, e.Owner, e.Revision, e.Database, hash, start, end)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrFence
	}
	e.Pack = hash
	return nil
}
