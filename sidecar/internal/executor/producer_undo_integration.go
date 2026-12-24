//go:build integration

package executor

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
)

// CaptureUndoForFixture exposes the real prior-state reader to producer
// contract tests. It cannot execute the proposed change.
func CaptureUndoForFixture(ctx context.Context, db *pgxpool.Pool, sql string) (string, error) {
	e := New(db, config.DefaultConfig(), time.Time{}, func(string, string, ...any) {})
	change, err := e.prepareConfigChange(ctx, sql)
	if err != nil {
		return "", err
	}
	if change == nil || change.rollbackSQL == "" {
		return "", ErrNoFaithfulRollback
	}
	return change.rollbackSQL, nil
}
