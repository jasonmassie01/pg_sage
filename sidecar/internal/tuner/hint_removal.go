package tuner

import (
	"context"
	"fmt"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// HintRemovalCategory is the finding category for installed
// hint_plan.hints rows whose sage.query_hints record was retired or
// marked broken.
const HintRemovalCategory = "query_hint_retirement"

// Retirement binds the exact recorded revision to the installed row.
// Query IDs are strings in JSON to survive map decoding above 2^53.
type Retirement struct {
	QueryID   int64  `json:"query_id,string"`
	Hint      string `json:"hint"`
	Status    string `json:"status"`
	Record    int64  `json:"record,string"`
	Revision  string `json:"revision"`
	Installed string `json:"installed"`
}

// hintRemovalFindings reconciles installed pg_hint_plan rows against
// durable metadata (C11). The revalidator only updates
// sage.query_hints; PostgreSQL keeps applying the installed hint until the
// row is deleted. For every query with a retired/broken sage hint and no
// live (active or dormant) one, whose hint_plan.hints row still holds that
// hint's text, a finding carrying the text-scoped BuildDeleteSQL is emitted
// so removal runs through the executor's retire_query_hint policy path (and
// is retried until the row is gone). Rows whose text pg_sage never recorded,
// such as an operator's later replacement, are left alone (tuning-02a).
func (t *Tuner) hintRemovalFindings(ctx context.Context) []analyzer.Finding {
	if h := t.hints(); t.pool == nil || h == nil || !h.HintTableReady {
		return nil
	}
	rows, err := t.pool.Query(ctx, `/* pg_sage tuner */
SELECT h.query_id,h.hints,q.status,q.id,q.revision,h.xmin::text||':'||h.ctid::text
 FROM hint_plan.hints h JOIN LATERAL (
   SELECT id,status,hint_text,xmin::text AS revision FROM sage.query_hints
   WHERE queryid=h.query_id ORDER BY id DESC LIMIT 1
 ) q ON q.hint_text=h.hints AND q.status IN ('retired','broken')
 WHERE h.application_name='' AND NOT EXISTS (
    SELECT FROM sage.query_hints live WHERE live.queryid=h.query_id
      AND live.status IN ('active','dormant','proposed'))
 ORDER BY h.query_id`)
	if err != nil {
		t.logFn("WARN", "tuner: reconcile installed hints: %v", err)
		return nil
	}
	defer rows.Close()
	var out []analyzer.Finding
	for rows.Next() {
		var r Retirement
		if err := rows.Scan(&r.QueryID, &r.Hint, &r.Status, &r.Record, &r.Revision, &r.Installed); err != nil {
			t.logFn("WARN", "tuner: scan installed hint: %v", err)
			return out
		}
		out = append(out, hintRemovalFinding(r))
	}
	if err := rows.Err(); err != nil {
		t.logFn("WARN", "tuner: reconcile installed hints rows: %v", err)
	}
	return out
}

func hintRemovalFinding(r Retirement) analyzer.Finding {
	queryID, hint, status := r.QueryID, r.Hint, r.Status
	return analyzer.Finding{
		Category:         HintRemovalCategory,
		Severity:         "info",
		ObjectType:       "query",
		ObjectIdentifier: fmt.Sprintf("queryid:%d", queryID),
		Title: fmt.Sprintf(
			"Remove %s pg_hint_plan hint for queryid %d", status, queryID),
		Detail: map[string]any{
			"queryid":      queryID,
			"hint_status":  status,
			"retire_guard": r,
			"hint_text":    hint,
		},
		Recommendation: "The hint was " + status + " by revalidation but is " +
			"still installed in hint_plan.hints. Only a reviewed retirement can be restored. " +
			"A broken hint needs a new, verified proposal.",
		RecommendedSQL: BuildDeleteSQL(queryID, hint),
		RollbackSQL:    BuildInsertSQL(queryID, hint),
		ActionRisk:     "safe",
	}
}
