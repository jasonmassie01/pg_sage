package executor

import (
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/policy"
)

// concurrentLockTimeout is the lock_timeout of an index statement with
// CONCURRENTLY (own setting). It waits for every older transaction on the
// table and lock_timeout counts that wait, so the general 30 s fails on any
// longer transaction. Meanwhile the statement stops neither reads nor
// writes. An operator's own safety.lock_timeout_ms still wins.
const concurrentLockTimeout = 15 * time.Minute

// waitsForOldTransactions reports the index action types that run with
// CONCURRENTLY; other top-level types (VACUUM, ALTER SYSTEM) do not wait
// for old transactions.
func waitsForOldTransactions(actionType string) bool {
	switch actionType {
	case "create_index_concurrently", "reindex_concurrently", "drop_unused_index",
		"revert_created_index":
		return true
	}
	return false
}

// ddlLockTimeoutMS is the lock_timeout for a statement of actionType.
// In-transaction DDL takes the tighter of the policy's
// lock_duration_ceiling_ms and safety.lock_timeout_ms. Top-level types
// (executionMode) are never capped by the policy: CREATE/REINDEX
// CONCURRENTLY waits on older transactions by design, and a short cap would
// mostly leave INVALID indexes behind.
func ddlLockTimeoutMS(actionType string, safetyMS int, ceilingMS int64) int {
	if waitsForOldTransactions(actionType) && safetyMS == config.DefaultLockTimeoutMs {
		return int(concurrentLockTimeout.Milliseconds())
	}
	if executionMode(actionType) == execTopLevel {
		return safetyMS
	}
	return int(policy.EffectiveLockTimeoutMS(ceilingMS, int64(safetyMS)))
}

// dropKindForActionType types the drops the catalog can make. Index drops
// are derivable: the finding carries the index definition as its rollback,
// so they are not non_dup_object_drop and keep their earned autonomy.
func dropKindForActionType(actionType string) policy.DropKind {
	switch actionType {
	case "drop_unused_index", "revert_created_index", "revert_created_statistics",
		ActionTypeReplaceIndex:
		return policy.DropDerivable
	}
	return ""
}
