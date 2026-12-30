package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DROP INDEX CONCURRENTLY finds its target by name, outside a transaction,
// and looks the name up again whenever it had to wait for a lock. No check
// made before it can stop another session from giving the name to another
// index meanwhile. So pg_sage first parks the approved index: it renames it
// in a transaction to a name nobody else uses, checks there that the renamed
// index is the approved one, and drops the new name. A rename that caught
// another index is rolled back, and nothing has changed.
//
// ALTER INDEX RENAME blocks neither reads nor writes. A drop that fails gives
// the index its name back, and resumeParkedIndexes does so after a crash.

// parkedPrefix and the index's own OID make its name while it is dropped.
const parkedPrefix = "pg_sage_drop_"

// parkedStateKey is the before_state key of the index a drop parks. The
// attempt is stored before the drop, so a restart finds the old name there.
const parkedStateKey = "parked_index"

const (
	restoreNameTimeout     = 10 * time.Second
	restoreNameLockTimeout = 5 * time.Second
)

// parkedIndex is one index and its name before the drop.
type parkedIndex struct {
	OID    uint32 `json:"oid"`
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

func (x indexFacts) parked() parkedIndex {
	return parkedIndex{OID: x.OID, Schema: x.Schema, Name: x.Name}
}

func (p parkedIndex) name() string { return fmt.Sprintf("%s%d", parkedPrefix, p.OID) }

func renameIndexSQL(schema, from, to string) string {
	return "ALTER INDEX " + pgx.Identifier{schema, from}.Sanitize() + " RENAME TO " +
		pgx.Identifier{to}.Sanitize()
}

// dropSQL is the approved statement with the parked name.
func (p parkedIndex) dropSQL(approved string) string {
	concurrently := ""
	if isConcurrentDrop(approved) {
		concurrently = "CONCURRENTLY "
	}
	return "DROP INDEX " + concurrently + pgx.Identifier{p.Schema, p.name()}.Sanitize()
}

func isConcurrentDrop(sql string) bool {
	words := strings.Fields(sql)
	return len(words) > 2 && strings.EqualFold(words[2], "CONCURRENTLY")
}

// indexNamedSQL is the OID of the relation $2 in schema $1, 0 for none.
const indexNamedSQL = `/* pg_sage executor */ SELECT COALESCE((SELECT c.oid
  FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = $1 AND c.relname = $2)::bigint, 0)`

// park renames the approved index on conn, the session that drops it, and
// refuses when the name led to another index.
func (d *indexDrop) park(ctx context.Context, conn topLevelSession) error {
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		return fmt.Errorf("begin the rename of %s: %w", d.drop.Name, err)
	}
	if err := d.renameChecked(ctx, conn); err != nil {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		// A session that cannot roll back fails its reset and is closed.
		_, _ = conn.Exec(clean, "ROLLBACK")
		return err
	}
	// Before COMMIT: when its answer is lost the index may be renamed.
	d.parked = true
	if _, err := conn.Exec(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("commit the rename of %s: %w", d.drop.Name, err)
	}
	return nil
}

func (d *indexDrop) renameChecked(ctx context.Context, conn topLevelSession) error {
	p := d.drop.parked()
	if _, err := conn.Exec(ctx, renameIndexSQL(p.Schema, p.Name, p.name())); err != nil {
		return d.renameError(err)
	}
	var oid int64
	if err := conn.QueryRow(ctx, indexNamedSQL, p.Schema, p.name()).Scan(&oid); err != nil {
		return fmt.Errorf("identify the renamed index %s: %w", p.Name, err)
	}
	if oid != int64(p.OID) {
		return refuseDrop("%s is another index now.", d.drop.quoted())
	}
	return nil
}

func (d *indexDrop) renameError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42P01": // undefined_table
			return refuseDrop("%s no longer exists.", d.drop.quoted())
		case "42501": // insufficient_privilege
			return &IndexDropRefusal{privilege: true, Sentence: fmt.Sprintf(
				"pg_sage must own %s to remove it safely, and it does not.", d.drop.quoted())}
		}
	}
	return wrapDDLError(err)
}

// unpark gives the index its name back when the drop failed with err. It
// runs after the drop's session is released, on a connection of its own, and
// also after an emergency stop: it undoes the stopped statement's first half.
func (d *indexDrop) unpark(ctx context.Context, err error) error {
	if d == nil || !d.parked || err == nil {
		return err
	}
	p := d.drop.parked()
	if nameErr := d.e.restoreIndexName(ctx, p); nameErr != nil {
		d.e.logFn("executor", "index %s.%s is still named %s: %v", p.Schema, p.Name,
			p.name(), nameErr)
		return fmt.Errorf("%w (the index is named %s until pg_sage can rename it back)", err,
			p.name())
	}
	return err
}

// restoreIndexName renames a parked index back. An index that is gone, or no
// longer has its parked name, needs nothing. A name that another index took
// meanwhile stays with that index.
func (e *Executor) restoreIndexName(ctx context.Context, p parkedIndex) error {
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreNameTimeout)
	defer cancel()
	return pgx.BeginFunc(clean, e.actionDB(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(clean, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'",
			restoreNameLockTimeout.Milliseconds())); err != nil {
			return fmt.Errorf("bound the rename: %w", err)
		}
		var oid int64
		if err := tx.QueryRow(clean, indexNamedSQL, p.Schema, p.name()).Scan(&oid); err != nil {
			return fmt.Errorf("look up the parked index: %w", err)
		}
		if oid != int64(p.OID) {
			return nil
		}
		if _, err := tx.Exec(clean, renameIndexSQL(p.Schema, p.name(), p.Name)); err != nil {
			return wrapDDLError(err)
		}
		if err := tx.QueryRow(clean, indexNamedSQL, p.Schema, p.Name).Scan(&oid); err != nil {
			return fmt.Errorf("identify the restored index: %w", err)
		}
		if oid != int64(p.OID) {
			return fmt.Errorf("the restored name leads to another index")
		}
		return nil
	})
}

// parkedIndexesSQL finds the indexes that still carry their parked name and
// that no session is dropping: a drop holds one of these locks on its index.
const parkedIndexesSQL = `/* pg_sage executor */ SELECT c.oid::bigint, n.nspname
  FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind = 'i' AND c.relname LIKE 'pg\_sage\_drop\_%'
   AND c.relname = '` + parkedPrefix + `' || c.oid::text
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_locks l
     WHERE l.locktype = 'relation' AND l.relation = c.oid
       AND l.database = (SELECT oid FROM pg_catalog.pg_database
                          WHERE datname = current_database())
       AND l.mode IN ('ShareUpdateExclusiveLock', 'AccessExclusiveLock'))
 ORDER BY c.oid`

// parkedNameSQL is the name index $1 had: from the attempt that parked it,
// or from the replacement whose old index it is.
const parkedNameSQL = `/* pg_sage executor */ SELECT COALESCE(
  (SELECT t.pre_state -> '` + parkedStateKey + `' ->> 'name' FROM sage.execution_attempt t
    WHERE t.pre_state -> '` + parkedStateKey + `' ->> 'oid' = $1::bigint::text
    ORDER BY t.id DESC LIMIT 1), ''),
  COALESCE((SELECT r.old_index FROM sage.index_replace r WHERE r.old_index_oid = $1::bigint
    ORDER BY r.id DESC LIMIT 1), '')`

// resumeParkedIndexes gives every index that a crash left parked its name
// back. It runs before the interrupted replacements, which look their old
// index up by name. While this executor runs a change it does nothing, and
// under a stop, a disabled executor or "Watch only" the index waits. A drop
// of another process that has not reached its lock loses its target and
// fails; it cannot reach another index.
func (e *Executor) resumeParkedIndexes(ctx context.Context) error {
	if e.pool == nil || e.inflight.count() > 0 {
		return nil
	}
	rows, err := e.pool.Query(ctx, parkedIndexesSQL)
	if err != nil {
		return fmt.Errorf("list the parked indexes: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parkedIndex, error) {
		var oid int64
		var p parkedIndex
		err := row.Scan(&oid, &p.Schema)
		p.OID = uint32(oid)
		return p, err
	})
	if err != nil {
		return fmt.Errorf("read the parked indexes: %w", err)
	}
	if len(found) == 0 {
		return nil
	}
	if err := e.manualMutationBlock(ctx); err != nil {
		return fmt.Errorf("%d index(es) named %s<oid> wait for their name: %w", len(found),
			parkedPrefix, err)
	}
	var failures error
	for _, p := range found {
		if err := e.resumeParkedIndex(ctx, p); err != nil {
			failures = errors.Join(failures, fmt.Errorf("index %s.%s: %w", p.Schema, p.name(), err))
		}
	}
	return failures
}

func (e *Executor) resumeParkedIndex(ctx context.Context, p parkedIndex) error {
	var replaced string
	if err := e.controlDB().QueryRow(ctx, parkedNameSQL, int64(p.OID)).
		Scan(&p.Name, &replaced); err != nil {
		return fmt.Errorf("look up its name before the drop: %w", err)
	}
	if p.Name == "" && replaced != "" {
		if parts, ok := splitRelationName(replaced); ok {
			p.Name = parts[len(parts)-1].text
		}
	}
	if p.Name == "" {
		return errors.New("pg_sage has no record of its name before the drop")
	}
	if err := e.restoreIndexName(ctx, p); err != nil {
		return err
	}
	e.logFn("executor", "index %s.%s has its name back after an interrupted drop", p.Schema, p.Name)
	return nil
}
