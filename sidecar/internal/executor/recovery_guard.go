package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/pgconf"
)

var errTargetChanged = errors.New("target changed since approval; obtain a fresh decision")

// recoveryGuard runs after both claim and admission, before the inverse.
// Existing finding-based index actions lacking proof of ownership must be
// reconciled by an operator. A label or SQL text alone never establishes it.
func recoveryGuard(ctx context.Context, pool *pgxpool.Pool, actionID int64, inverse string) error {
	if err := RejectSignalRollback(inverse); err != nil {
		return err
	}
	var forward string
	var raw []byte
	var hasFinding bool
	err := pool.QueryRow(ctx, `/* pg_sage executor */ SELECT sql_executed,
       COALESCE(before_state,'{}'::jsonb), COALESCE(finding_id,0)>0
       FROM sage.action_log WHERE id=$1`, actionID).Scan(&forward, &raw, &hasFinding)
	if err != nil {
		return fmt.Errorf("read recovery evidence: %w", err)
	}
	var state struct {
		createdIndexIdentity
		Attempt int64           `json:"execution_attempt_id"`
		Config  json.RawMessage `json:"config_change"`
		Target  string          `json:"target_incarnation"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return fmt.Errorf("decode recovery evidence: %w", err)
	}
	if isIndexCreation(forward) && (hasFinding || state.Attempt != 0 || state.OID != 0) {
		if state.Attempt > 0 && state.Definition == "" {
			return errTargetChanged
		}
		return checkCreatedObject(ctx, pool, forward, inverse, state.createdIndexIdentity)
	}
	if state.Attempt > 0 && len(state.Config) > 0 {
		return checkConfigRecovery(ctx, pool, forward, state.Target)
	}
	return nil
}

func checkCreatedObject(ctx context.Context, pool *pgxpool.Pool, forward, inverse string,
	recorded createdIndexIdentity) error {
	if err := checkIndexRollback(forward, inverse); err != nil {
		return err
	}
	schema, _, name, _, ok := parsedIndex(forward)
	if !ok || recorded.OID <= 0 || recorded.Name != (pgx.Identifier{schema, name}).Sanitize() {
		return fmt.Errorf("%w: no proof of index ownership", ErrRollbackMismatch)
	}
	target, ok := droppedIndexTarget(inverse)
	if !ok {
		return ErrRollbackMismatch
	}
	var definition string
	err := queryRowPinned(ctx, pool, `/* pg_sage executor */ SELECT pg_get_indexdef(indexrelid)
        FROM pg_catalog.pg_index WHERE indexrelid=pg_catalog.to_regclass($1)
          AND indexrelid::bigint=$2 AND indisvalid AND indisready`,
		[]any{target, recorded.OID}, &definition)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("confirm index identity before recovery: %w", err)
	}
	matches := err == nil && (recorded.Definition == "" || recorded.Definition == definition ||
		sameIndexDefinition(recorded.Definition, definition))
	if !matches {
		return fmt.Errorf("%w: index no longer owned", errTargetChanged)
	}
	return nil
}

// configIdentity includes the attnum to catch DROP/ADD of the same column.
func configIdentity(ctx context.Context, pool *pgxpool.Pool, sql string) (string, error) {
	var oid string
	var err error
	if stmt, ok := ParseSetColumnStatistics(sql); ok {
		err = pool.QueryRow(ctx, columnIdentitySQL, stmt.Table, stmt.Column, stmt.Only).Scan(&oid)
	} else if stmt, ok := pgconf.ParseAlterTableReloptions(sql); ok {
		err = pool.QueryRow(ctx, `SELECT to_regclass($1)::oid::text`, stmt.Table).Scan(&oid)
	} else if stmt, ok := parseRoleBudgetSQL(sql); ok {
		err = pool.QueryRow(ctx, `SELECT oid::text FROM pg_roles WHERE rolname=$1`, stmt.Role).
			Scan(&oid)
	} else {
		err = pool.QueryRow(ctx,
			`SELECT oid::text FROM pg_database WHERE datname=current_database()`).
			Scan(&oid)
	}
	if err != nil {
		return "", fmt.Errorf("resolve configuration target: %w", err)
	}
	return oid, nil
}

func checkConfigRecovery(ctx context.Context, pool *pgxpool.Pool, sql, target string) error {
	id, err := configIdentity(ctx, pool, sql)
	if err != nil {
		return err
	}
	if target == "" || id != target {
		return errTargetChanged
	}
	if stmt, ok := pgconf.ParseAlterSystem(sql); ok {
		return checkSystemRecovery(ctx, pool, stmt)
	}
	c := &configChange{}
	if stmt, ok := ParseSetColumnStatistics(sql); ok {
		c.kind, c.colStats = configKindColumnStatistics, stmt
		if !stmt.Only {
			prior := int16(stmt.Target)
			if err := checkDescendantTargets(ctx, pool, stmt, &prior); err != nil {
				return err
			}
		}
	} else if stmt, ok := pgconf.ParseAlterTableReloptions(sql); ok {
		c.kind, c.table = configKindReloption, stmt
	} else if stmt, ok := parseRoleBudgetSQL(sql); ok {
		c.kind, c.role = configKindRoleBudget, stmt
	} else if stmt, ok := pgconf.ParseAlterDatabase(normalizeSQLText(sql)); ok {
		c.kind, c.database = configKindDatabaseGUC, stmt
	} else {
		return ErrNoFaithfulRollback
	}
	state, note, _ := (&Executor{pool: pool}).readBackConfig(ctx, c)
	if state == readbackNotInEffect && c.kind == configKindDatabaseGUC {
		return checkStoredDatabaseSetting(ctx, pool, c.database, note)
	}
	if state != readbackInEffect {
		return fmt.Errorf("%w: %s", errTargetChanged, note)
	}
	return nil
}

// checkSystemRecovery admits the recovery of an ALTER SYSTEM while the
// forward's own value is live with nothing pending, or still stored in
// postgresql.auto.conf: waiting for a restart, for a backend's SIGHUP, or
// shadowed. Another value in the file, even one waiting for a restart
// behind a live forward, means someone else changed it since.
func checkSystemRecovery(ctx context.Context, pool *pgxpool.Pool,
	stmt pgconf.SystemStmt) error {
	row, err := readSettingRow(ctx, pool, stmt.Name)
	if err != nil {
		return err
	}
	state, _ := classifyReadback(row, stmt)
	if state == readbackInEffect && !row.PendingRestart {
		return nil
	}
	note := fmt.Sprintf("%s reads %s (%s, pending restart %t)", stmt.Name, row.Setting,
		state, row.PendingRestart)
	stored, err := autoConfHolds(ctx, pool, stmt)
	if err != nil {
		return fmt.Errorf("%w: %s; postgresql.auto.conf is not readable: %w",
			errTargetChanged, note, err)
	}
	if !stored {
		return fmt.Errorf("%w: %s and postgresql.auto.conf no longer holds the change",
			errTargetChanged, note)
	}
	return nil
}

// autoConfHolds reports whether postgresql.auto.conf still holds stmt: its
// value (compared in the setting's unit) or, for a RESET, no entry at all.
// pg_file_settings is readable by superusers (or by grant); unreadable
// refuses the recovery.
func autoConfHolds(ctx context.Context, pool *pgxpool.Pool, stmt pgconf.SystemStmt) (
	bool, error) {
	row, err := readSettingRow(ctx, pool, stmt.Name)
	if err != nil {
		return false, err
	}
	var stored string
	err = pool.QueryRow(ctx, `/* pg_sage executor */ SELECT setting
  FROM pg_catalog.pg_file_settings
  WHERE lower(name)=lower($1) AND sourcefile ~ '(^|[/\\])postgresql[.]auto[.]conf$'
  ORDER BY seqno DESC LIMIT 1`, stmt.Name).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return stmt.Reset, nil
	}
	if err != nil {
		return false, fmt.Errorf("read pg_file_settings for %s: %w", stmt.Name, err)
	}
	return !stmt.Reset && storedSettingMatches(row, stored, stmt.Value), nil
}

// storedSettingMatches compares a configuration file value with the wanted
// value in the setting's own type and unit.
func storedSettingMatches(row settingRow, stored, want string) bool {
	row.Setting = pgconf.Unquote(stored)
	if row.VarType == "integer" || row.VarType == "real" {
		v, err := pgconf.ToBaseUnits(stored, row.Unit)
		if err != nil {
			return false
		}
		row.Setting = strconv.FormatFloat(v, 'f', -1, 64)
	}
	return settingMatches(row, want)
}

// checkStoredDatabaseSetting admits the recovery of an ALTER DATABASE SET
// that is shadowed in a fresh session while pg_db_role_setting still holds
// the forward's value.
func checkStoredDatabaseSetting(ctx context.Context, pool *pgxpool.Pool,
	stmt pgconf.DatabaseStmt, note string) error {
	stored, err := captureDatabaseSetting(ctx, pool, stmt)
	if err != nil {
		return fmt.Errorf("%w: %s; stored database setting unreadable: %w",
			errTargetChanged, note, err)
	}
	holds := stmt.Reset && stored.Value == nil ||
		!stmt.Reset && stored.Value != nil && strings.EqualFold(*stored.Value, stmt.Value)
	if !holds {
		return fmt.Errorf("%w: %s and pg_db_role_setting no longer holds the change",
			errTargetChanged, note)
	}
	return nil
}

// A recursive SET STATISTICS affects all descendants. A newly attached
// child with the same target still changes what the operator approved.
const columnIdentitySQL = `/* pg_sage executor */ WITH RECURSIVE affected(oid) AS (
 SELECT pg_catalog.to_regclass($1)::oid
 UNION SELECT i.inhrelid FROM affected a
 JOIN pg_catalog.pg_inherits i ON i.inhparent=a.oid WHERE NOT $3::boolean
)
SELECT jsonb_agg(jsonb_build_array(a.attrelid,a.attnum,a.atttypid,a.atttypmod,
 a.attcollation,c.relowner) ORDER BY a.attrelid)::text
FROM affected r JOIN pg_catalog.pg_attribute a ON a.attrelid=r.oid
JOIN pg_catalog.pg_class c ON c.oid=r.oid WHERE a.attname=$2 AND NOT a.attisdropped`
