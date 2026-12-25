package coordinator

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Enqueue records the grade and its follow-up in one transaction. The
// initial lease expires on commit. This process and a new leader use the
// same conditional update, so only one worker can spend the reserved budget.
func (c *Coordinator) Enqueue(ctx context.Context, tx pgx.Tx, id int64) error {
	if c == nil || c.Config == nil || tx == nil || id <= 0 || c.Database == "" || c.Owner == "" ||
		!c.Config.Review.Enabled || !c.Config.Review.DeepReview.Enabled {
		return errors.New("queue review requires an enabled database, grade and owner")
	}
	if err := c.expireWork(ctx, tx); err != nil {
		return err
	}
	current := *c
	current.Model = c.Model.SelectModel()
	tag, err := tx.Exec(ctx, createClaim, current.databaseArgs(id, 0, false)...)
	if err != nil {
		return fmt.Errorf("queue review %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		// One investigation per database. A grade arriving during a long
		// observation gets an explicit disposition and no model or read budget.
		tag, err = tx.Exec(ctx, createClaim, current.databaseArgs(id, 0, true)...)
		if err != nil {
			return fmt.Errorf("record overlap for review %d: %w", id, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("cannot bind graded review %d", id)
		}
	}
	_, err = tx.Exec(ctx, `/* pg_sage */
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 VALUES($1,'grade',1,$2,'done','rubric recorded',to_jsonb($1::bigint),now())`, id, c.Owner)
	if err != nil {
		return fmt.Errorf("record grade stage for review %d: %w", id, err)
	}
	return nil
}

func (c *Coordinator) databaseArgs(id int64, lease int, busy bool) []any {
	d := c.Config.Review.DeepReview
	calls, tokens := d.MaxToolCalls, d.MaxTokens
	state, reason := "investigating", ""
	if busy {
		state, reason = "inconclusive", "another investigation is active for this database"
		calls, tokens = 0, 0
	} else if lease == 0 {
		state, reason = "queued", "queued after grading"
	}
	return []any{c.Database, c.Owner, lease, id, d.MaxDays, calls, tokens,
		d.HistoryProfile, c.Model.ModelName, c.contract(), state, reason, c.historyID()}
}
