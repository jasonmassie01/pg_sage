package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/extstats"
)

// CREATE STATISTICS execution (owner decision 2026-10-04, PR #110). Only
// the pg_sage form parsed by extstats runs; its ANALYZE runs in the same
// transaction, and its rollback is the drop of exactly the created object.

// isPgSageCreateStatistics reports the CREATE STATISTICS form pg_sage runs.
func isPgSageCreateStatistics(sql string) bool {
	_, err := extstats.ParseCreate(sql)
	return err == nil
}

// isPgSageDropStatistics reports the DROP STATISTICS form pg_sage runs.
func isPgSageDropStatistics(sql string) bool {
	_, err := extstats.ParseDrop(sql)
	return err == nil
}

// checkStatisticsForm refuses any CREATE/DROP STATISTICS but the pg_sage
// form (normalized is the comment-free, whitespace-folded statement).
func checkStatisticsForm(normalized, prefix string) error {
	var err error
	switch prefix {
	case "CREATE STATISTICS":
		_, err = extstats.ParseCreate(normalized)
	case "DROP STATISTICS":
		_, err = extstats.ParseDrop(normalized)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDisallowedSQL, err)
	}
	return nil
}

// statisticsRollback is the rollback a CREATE STATISTICS runs with: the
// derived drop of the created object when none is given, the given one
// when it drops exactly that object, else ErrRollbackMismatch (a revert
// would drop someone else's statistics). Other statements keep theirs.
func statisticsRollback(sql, rollbackSQL string) (string, error) {
	c, err := extstats.ParseCreate(sql)
	if err != nil {
		if extstats.IsCreate(sql) {
			return "", fmt.Errorf("%w: %v", ErrDisallowedSQL, err)
		}
		return rollbackSQL, nil
	}
	if strings.TrimSpace(rollbackSQL) == "" {
		return c.Rollback(), nil
	}
	if !extstats.Undoes(c, rollbackSQL) {
		return "", fmt.Errorf("%w: %q does not undo %q", ErrRollbackMismatch, rollbackSQL, sql)
	}
	return rollbackSQL, nil
}

// prepareFindingRollback gives a statistics finding its rollback, and a
// drop its CONCURRENTLY restore, before it is queued or run: action_log
// then stores the restore the monitor and the operator rollback both run.
func prepareFindingRollback(f *analyzer.Finding) error {
	if isDropActionSQL(f.RecommendedSQL) {
		f.RollbackSQL = storedRollbackSQL(f.RecommendedSQL, f.RollbackSQL)
		return nil
	}
	rollback, err := statisticsRollback(f.RecommendedSQL, f.RollbackSQL)
	if err != nil {
		return err
	}
	f.RollbackSQL = rollback
	return nil
}

// ExecStatistics runs a pg_sage CREATE STATISTICS and the ANALYZE that
// builds it in one transaction under statement_timeout (per statement)
// and lock_timeout: a failure of either leaves nothing behind.
func ExecStatistics(
	ctx context.Context, pool *pgxpool.Pool, sql string, timeout time.Duration,
	opts ...DDLOption,
) error {
	return (&Executor{pool: pool}).execStatisticsRecorded(ctx, sql, timeout, nil, opts...)
}

func (e *Executor) execStatisticsRecorded(ctx context.Context, sql string,
	timeout time.Duration, before map[string]any, opts ...DDLOption) error {
	if err := ValidateExecutorSQL(sql); err != nil {
		return fmt.Errorf("SQL validation: %w", err)
	}
	c, err := extstats.ParseCreate(sql)
	if err != nil {
		return fmt.Errorf("SQL validation: %w: %v", ErrDisallowedSQL, err)
	}
	analyze := c.Analyze()
	if err := ValidateExecutorSQL(analyze); err != nil {
		return fmt.Errorf("SQL validation: %w", err)
	}
	o := applyDDLOpts(opts)
	var target analyzeAdmission
	if err := guardStatisticsWrite(ctx, sql, before, &o, &target); err != nil {
		return err
	}
	if target.Relation == 0 {
		captureStatisticsTable(&o, c.QualifiedTable(), &target)
	}
	if err := execStatementsInTransaction(ctx, e.actionDB(), timeout, o, sql, analyze); err != nil {
		return err
	}
	markAnalyzed(e.analyzeKey(target))
	return nil
}

// Standalone ExecStatistics has no preflight snapshot. Resolve the physical
// target before COMMIT, while the transaction still holds its relation lock.
func captureStatisticsTable(o *ddlOpts, table string, target *analyzeAdmission) {
	after := o.after
	o.after = func(ctx context.Context, tx pgx.Tx) error {
		if after != nil {
			if err := after(ctx, tx); err != nil {
				return err
			}
		}
		err := tx.QueryRow(ctx, `SELECT d.oid,pg_catalog.to_regclass($1)::oid
     FROM pg_catalog.pg_database d WHERE d.datname=pg_catalog.current_database()`, table).
			Scan(&target.Database, &target.Relation)
		if err != nil {
			return fmt.Errorf("identify table analyzed by CREATE STATISTICS: %w", err)
		}
		return nil
	}
}

// The table lock, fresh attribute identity check, CREATE, ANALYZE and
// identity capture all use the same transaction. A failed capture rolls
// the CREATE back. The stricter SRE path also proves useful data was built.
func guardStatisticsWrite(ctx context.Context, sql string, before map[string]any,
	o *ddlOpts, target *analyzeAdmission) error {
	r := statisticsRun(ctx)
	sre := r != nil
	if !sre {
		t, ok := before["effect_target"].(effectTarget)
		if !ok {
			if before[attemptKey] != nil {
				return ErrStatisticsTargetInvalid
			}
			return nil
		}
		if t.Statistics == nil {
			return ErrStatisticsTargetInvalid
		}
		r = &sreStatisticsRun{Target: *t.Statistics, SQL: sql}
	}
	target.Database, target.Relation = r.Target.DatabaseOID, r.Target.TableOID
	o.before = r.guard
	o.after = func(ctx context.Context, tx pgx.Tx) error {
		if sre {
			if err := r.verify(ctx, tx); err != nil {
				return err
			}
		} else {
			c, err := extstats.ParseCreate(sql)
			if err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `SELECT s.oid FROM pg_catalog.pg_statistic_ext s
    JOIN pg_catalog.pg_namespace n ON n.oid=s.stxnamespace
    WHERE n.nspname=$1 AND s.stxname=$2 AND s.stxrelid=$3`,
				c.Schema.Name, c.Name.Name, r.Target.TableOID).Scan(&r.ObjectOID)
			if err != nil {
				return fmt.Errorf("capture statistics identity: %w", err)
			}
		}
		if before != nil {
			before["created_statistics_oid"] = r.ObjectOID
			before["recovery_limit"] = "Object removal only. ANALYZE statistics are not restored."
		}
		return nil
	}
	return nil
}
