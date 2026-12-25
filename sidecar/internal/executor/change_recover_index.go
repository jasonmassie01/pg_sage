package executor

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/store"
)

// Require both catalog identities and the original definition before
// considering a cleanup. A missing, renamed or replaced object is unknown.
func (e *Executor) recoveredIndex(ctx context.Context, a store.QueuedAction,
	b watchedBuild, index, relation string, before map[string]any) (bool, error) {
	var valid bool
	var definition string
	err := e.controlDB().QueryRow(ctx, `/* pg_sage executor */
 SELECT indisvalid AND indisready,pg_catalog.pg_get_indexdef(indexrelid)
 FROM pg_catalog.pg_index WHERE indexrelid=$1::oid AND indrelid=$2::oid
 AND indrelid=to_regclass($3) AND indexrelid=to_regclass($4) AND indislive`,
		b.OID, b.Table, relation, index).Scan(&valid, &definition)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || !sameIndexDefinition(a.ProposedSQL, definition) {
		return false, err
	}
	if valid {
		e.recordCreatedIndexIdentity(ctx, index, before)
		def, _ := before["created_index_definition"].(string)
		return before["created_index_oid"] == b.OID && sameIndexDefinition(a.ProposedSQL, def), nil
	}
	if !b.Absent {
		return false, nil
	}
	return e.interruptedIndex(ctx, a, b, index, before)
}

// The ordinary remnant handler rechecks the OIDs, validity and active
// builds under its lock. Emergency stop and changed authority still win.
func (e *Executor) interruptedIndex(ctx context.Context, a store.QueuedAction, b watchedBuild,
	index string, before map[string]any) (bool, error) {
	ctx, release, err := e.ReserveStart(ctx, a.ProposedSQL)
	if err != nil {
		return false, err
	}
	defer release()
	if err = e.manualMutationBlock(ctx); err != nil {
		before["cleanup_withheld"] = true
		return true, store.ErrInterruptedIndex
	}
	run := e.remnantRunFor(a.ProposedSQL)
	clean, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result := run.dropRemnants(clean,
		[]remnantCandidate{{Index: index, OID: b.OID, TableOID: b.Table}})
	recordRemnantCleanup(before, result)
	switch result.Outcome {
	case remnantDropped, remnantCleanupFailed:
		return true, store.ErrInterruptedIndex
	default:
		return false, nil
	}
}
