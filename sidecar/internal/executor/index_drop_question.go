package executor

import (
	"context"
	"errors"

	"github.com/pg-sage/sidecar/internal/store"
)

// RecheckDropQuestions handles direct execution from a finding. Inspect
// pending questions immediately, using their own evidence, so a concurrent
// refreshed proposal survives an old operator request.
func (e *Executor) RecheckDropQuestions(ctx context.Context, findingID int, sql string) error {
	if findingID <= 0 || !isDropActionSQL(sql) || e == nil || e.pool == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropCheckTimeout)
	defer cancel()
	s := store.NewActionStore(e.pool)
	pending, err := s.ListPendingByFinding(ctx, findingID)
	if err != nil {
		return err
	}
	for _, a := range pending {
		if a.ProposedSQL != sql {
			continue
		}
		err := e.CheckQueuedIndexDrop(ctx, a)
		if err == nil {
			continue
		}
		var refusal *IndexDropRefusal
		if !errors.As(err, &refusal) {
			return err
		}
		if refusal.Code() == "missing_privilege" {
			continue
		}
		if err := s.SupersedeDropQuestion(ctx, a); err != nil {
			return err
		}
	}
	return nil
}
