package analyzer

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/pg-sage/sidecar/internal/backendguard"
)

// The regular cycle and the fast path both write the finding before they
// record its recommendation. Give both writes the same observed identity.
// Keep the object key stable for the operator's history and suppressions.
func bindOrdinarySignals(database string, findings []Finding) []Finding {
	var out []Finding
	for i, f := range findings {
		switch f.Category {
		case "lock_chain", "runaway_query", "connection_leak":
		default:
			continue
		}
		op, pid, ok := backendguard.ParseSignal(f.RecommendedSQL)
		if !ok {
			continue
		}
		if out == nil {
			out = slices.Clone(findings)
		}
		f.Detail = maps.Clone(f.Detail)
		out[i] = observedSignal(database, f, op, pid)
	}
	if out == nil {
		return findings
	}
	return out
}

func observedSignal(database string, f Finding, op string, pid int) Finding {
	delete(f.Detail, backendguard.GenerationField)
	delete(f.Detail, "signal_target")
	raw, err := json.Marshal(f.Detail)
	generation := backendguard.SignalGeneration(database, f.Category, f.RecommendedSQL, raw)
	state := f.Detail["root_blocker_state"]
	_, waiting := f.Detail["lock_witness"].(backendguard.LockWitness)
	lockOK := op == "cancel" && (state == "active" || waiting) ||
		op == "terminate" && state == "idle in transaction"
	if err != nil || generation == "" || f.Category == "lock_chain" && !lockOK {
		f.RecommendedSQL, f.RollbackSQL, f.ActionRisk = "", "", ""
		f.Recommendation = "Review the current session in Cases. This observation cannot " +
			"confirm an active statement for pg_sage to act on."
		return f
	}
	f.Detail[backendguard.GenerationField] = generation
	f.Detail["signal_target"] = map[string]any{
		"pid": pid, "backend_start": f.Detail["backend_start"], "query_start": f.Detail["query_start"],
	}
	f.ActionRisk = "moderate"
	f.Recommendation = "Review the active statement before approving cancellation. " +
		"Cancellation can abort the current transaction."
	if op == "terminate" {
		f.ActionRisk = "high"
		f.Recommendation = "Review the session and try cancellation first. " +
			"Termination disconnects the client and rolls back its transaction."
	}
	if op == "terminate" && f.Category == "lock_chain" {
		f.Recommendation = "Review the idle transaction and its waiter. Ending the session disconnects " +
			"the client and rolls back unsaved changes."
	}
	if waiting && op == "cancel" {
		f.Recommendation = "Cancel the waiting change. Leave the reader running."
	}
	if f.Category == "runaway_query" {
		f.Title = fmt.Sprintf("Runaway query on PID %d awaiting review", pid)
		f.Detail["state"] = "awaiting_review"
	}
	return f
}
