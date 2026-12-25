package coordinator

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The failure, blocked stages and final disposition commit under the same fence.
type stageStop struct {
	code    string
	failure *stageFailure
}

func (e *episode) failedStage() string {
	switch e.Phase {
	case "grade":
		if e.Revision > 1 {
			return "grade_reload"
		}
	case "evidence pack":
		return "pack"
	case "candidate storage":
		return "candidates"
	case "model review":
		return "model"
	case "updated decision evidence":
		return "pack_refresh"
	}
	return e.Phase
}

// An observation wake reuses the report. Only the fresh read, any needed
// refresh and the proposal are due again. Model tools are optional requests,
// so a missing call is never evidence of a skipped tool.
func (e *episode) expectedStages() []string {
	names := []string{"discovery", "proposal"}
	if e.Pack == "" || string(e.Report) == "{}" {
		names = append(names, "pack", "candidates", "index_retirement", "vacuum_debt",
			"model", "experiment", "decision")
		for _, g := range e.generators() {
			names = append(names, g.Name())
		}
	}
	switch e.Phase {
	case "updated decision evidence", "observation":
		names = append(names, e.failedStage())
	}
	return names
}

// A failed generator may already have its own more precise failure receipt.
// Never overwrite it or hide a prior clone result under a new skip.
func (e *episode) recordStop(ctx context.Context, tx pgx.Tx, why string, stop stageStop) error {
	names := e.expectedStages()
	failed := ""
	var payload any
	if stop.failure != nil {
		raw, err := json.Marshal(stop.failure)
		if err != nil {
			return fmt.Errorf("encode failure receipt for review %d: %w", e.RunID, err)
		}
		// Unprepared connections cannot infer a codec for a Go structure.
		payload = string(raw)
		failed = e.failedStage()
		names = append(names, failed)
	}
	_, err := tx.Exec(ctx, `/* pg_sage */
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT $1,n,$2,$3,CASE WHEN n=$7 THEN 'failed' ELSE 'skipped' END,$4,
  CASE WHEN n=$7 THEN $8::jsonb
   ELSE jsonb_build_object('skip_code',$9::text,'phase',$5::text) END,now()
 FROM (SELECT DISTINCT unnest($6::text[]) AS n) AS stages
 WHERE NOT EXISTS(SELECT FROM sage.review_stage_run s
  WHERE s.run_id=$1 AND s.stage=n AND (s.attempt=$2 OR n='experiment'))`,
		e.RunID, e.Revision, e.Owner, why, e.Phase, names, failed, payload, stop.code)
	return err
}
