package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

var ErrFindingUndo = errors.New("the saved undo is missing or changed. Review this finding again")

type savedUndoKey struct{}

// ExecuteFinding is the browser's direct path. The caller may echo an inverse
// for comparison. Only the stored proposal or a live definition can supply one.
func (e *Executor) ExecuteFinding(ctx context.Context, id int, sql, echo string,
	user *int) (int64, error) {
	if exposureActionType(sql) != "" {
		return e.ExecuteManual(ctx, id, sql, "", user)
	}
	if !IsIndexReplaceSQL(sql) {
		if err := ValidateExecutorSQL(sql); err != nil {
			return 0, fmt.Errorf("SQL validation: %w", err)
		}
	}
	var inverse string
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */
    SELECT COALESCE(rollback_sql,'') FROM sage.findings
    WHERE id=$1 AND recommended_sql=$2 AND status='open'
    AND acted_on_at IS NULL AND resolved_at IS NULL`, id, sql).Scan(&inverse)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrFindingNotActionable
	}
	if err != nil {
		return 0, fmt.Errorf("read finding undo: %w", err)
	}
	if echo != "" && strings.TrimSpace(echo) != strings.TrimSpace(inverse) {
		return 0, ErrFindingUndo
	}
	switch categorizeAction(sql) {
	case "create_index", ActionTypeReplaceIndex:
		if strings.TrimSpace(inverse) == "" {
			return 0, ErrFindingUndo
		}
		if err := checkIndexRollback(sql, inverse); !IsIndexReplaceSQL(sql) && err != nil {
			return 0, fmt.Errorf("%w: %w", ErrFindingUndo, err)
		}
	case "drop_index":
		// Capture pg_get_indexdef on the acting connection under the lease.
		return e.ExecuteManual(ctx, id, sql, "", user)
	}
	ctx = context.WithValue(ctx, savedUndoKey{}, inverse)
	return e.ExecuteManual(ctx, id, sql, inverse, user)
}
