package executor

import (
	"context"
	"errors"
	"fmt"

	"github.com/pg-sage/sidecar/internal/store"
)

// CheckQueuedIndexDrop checks a pending index drop at the moment a person
// approves it. Unavailable evidence must never count as permission to drop.
func (e *Executor) CheckQueuedIndexDrop(ctx context.Context, a store.QueuedAction) error {
	if a.Status != "pending" || a.RevertsActionID != nil ||
		isRecoveryOrReplace(a) || !isDropActionSQL(a.ProposedSQL) {
		return nil
	}
	if e == nil || e.pool == nil {
		return errors.New("an index drop requires a live database check")
	}
	check, cancel := context.WithTimeout(ctx, dropCheckTimeout)
	defer cancel()
	var category, detail string
	var current bool
	err := e.pool.QueryRow(check, `/* pg_sage executor */ SELECT category,
		COALESCE(detail, '{}'::jsonb)::text,
		status = 'open' AND acted_on_at IS NULL AND resolved_at IS NULL
			AND recommended_sql IS NOT DISTINCT FROM $2::text
		FROM sage.findings WHERE id = $1`, a.FindingID, a.ProposedSQL).
		Scan(&category, &detail, &current)
	if err == nil && category == "unused_index" && !current {
		return refuseDrop("This finding changed. Review the current unused index recommendation.")
	}
	if err == nil {
		_, err = e.planIndexDrop(check, a.ProposedSQL, category, detailMap([]byte(detail)))
	}
	// Agent requests can arrive before a proposal is stored. When the
	// question carries a target, check the same shape that pinConfiguration saved.
	if err == nil && category == "unused_index" && a.PreconditionHash != "" {
		var target effectTarget
		target, err = readEffectTarget(check, e.pool, a.ProposedSQL)
		if err == nil && target.digest() != a.PreconditionHash {
			return refuseDrop("The index or its table changed. Review the current recommendation.")
		}
	}
	if err != nil && !errors.Is(err, ErrIndexDropRefused) {
		return fmt.Errorf("check the index drop before approval: %w", err)
	}
	return err
}
