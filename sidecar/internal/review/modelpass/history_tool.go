package modelpass

import (
	"encoding/json"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

func historyTool(d Deps) agentloop.Tool {
	const base = "Summarize the last 1 to 24 completed UTC hours on this database. "
	const head = `{"type":"object","properties":{"hours":{"type":"integer","minimum":1,"maximum":24}`
	const tail = `},"required":["hours"],"additionalProperties":false}`
	t := agentloop.Tool{Name: "read_review_history", Cost: 1, Run: d.ReadHistory,
		Description: base, Parameters: json.RawMessage(head + tail)}
	if sqlast.Available() {
		t.Description += "Optional SQL selects up to 5 fields from review_hourly " +
			"(calls, exec_ms, mean_ms, reads, temp_writes, rows_returned) or review_coverage " +
			"(db_exec_ms, sampled_exec_ms, sampled_queryids, snapshots, epoch_breaks). " +
			"Both have hour and hours_ago (1 = latest). Use fields or aggregates " +
			"(min, max, sum, avg of numeric fields, count(*)). No aliases. " +
			"Optional WHERE with up to 3 numeric comparisons joined by AND. " +
			"For fields, optional ORDER BY one column. LIMIT 1 to 8. " +
			"Example SELECT hours_ago, calls FROM review_hourly WHERE calls > 0 ORDER BY calls DESC"
		const optional = `,"sql":{"type":"string","minLength":1,"maxLength":512}`
		t.Parameters = json.RawMessage(head + optional + tail)
	}
	return t
}
