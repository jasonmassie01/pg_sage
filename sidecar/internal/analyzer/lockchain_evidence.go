package analyzer

import "github.com/pg-sage/sidecar/internal/backendguard"

// lockChainDetail builds the Detail map shared by all lock chain findings.
func lockChainDetail(c LockChain) map[string]any {
	detail := map[string]any{
		"oldest_wait_since":  c.OldestWaitSince,
		"protected":          c.Protected,
		"root_blocker_pid":   c.RootBlockerPID,
		"root_blocker_query": truncateQuery(c.RootBlockerQuery, 200),
		"root_blocker_state": c.RootBlockerState,
		"root_blocker_app":   c.RootBlockerApp,
		"root_blocker_since": c.RootBlockerSince,
		"locked_relation":    c.LockedRelation,
		"blocker_mode":       c.BlockerMode,
		"chain_depth":        c.ChainDepth,
		"blocked_pids":       c.BlockedPIDs,
		"total_blocked":      c.TotalBlocked,
	}
	if len(c.LockedRelations) > 1 {
		detail["locked_relations"] = c.LockedRelations
		detail["total_relations"] = c.TotalRelations
	}
	addBackendEvidence(detail, c)
	return detail
}

// addBackendEvidence records the identity the executor re-checks before
// an approved pg_cancel_backend/pg_terminate_backend: pid, backend_start
// (pins the session across PID reuse), query_start, query_id, the first
// 200 characters of the query (compared with LEFT(query, 200)) and
// application_name.
func addBackendEvidence(detail map[string]any, c LockChain) {
	if c.RootBlockerState == "idle in transaction" && c.MaySignal && !c.Protected &&
		c.StrongWaitPID == 0 && !c.OnlyAdvisory && !c.OldestWaitSince.IsZero() {
		detail["idle_block"] = backendguard.IdleBlock{StateChange: c.StateChange,
			TransactionStart: c.TransactionStart, WaiterPID: c.WaiterPID, WaiterStart: c.WaiterStart}
	}
	detail["pid"] = c.RootBlockerPID
	detail["query_start"] = c.RootBlockerSince
	detail["query_id"] = c.RootBlockerQueryID
	detail["query"] = leftChars(c.RootBlockerQuery, 200)
	detail["app_name"] = c.RootBlockerApp
	if !c.RootBlockerBackendStart.IsZero() {
		detail["backend_start"] = c.RootBlockerBackendStart
	}
}

// leftChars mirrors SQL LEFT(s, n): the first n characters (not bytes).
func leftChars(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
