package schema

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Recreate the actual older schema. Narrowing a modern queue in place
// would retain a trigger installed after the widening migration.
func integerQueuePool(t *testing.T, label string) *pgxpool.Pool {
	t.Helper()
	pool := newPool(t, label)
	restoreDump(t, pool, v250SageDump)
	var before bool
	err := pool.QueryRow(t.Context(), `SELECT
		pg_typeof((NULL::sage.action_queue).finding_id) = 'integer'::regtype
		AND NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid='sage.action_queue'::regclass
			AND tgname='record_change_origin')`).Scan(&before)
	if err != nil || !before {
		t.Fatalf("expected a pre-widening queue, got %v: %v", before, err)
	}
	return pool
}

// The queue ID remains a local sequence. Its finding link must have the
// same range as findings.id, including after upgrading a populated queue.
func TestQueueFindingIDUpgrade(t *testing.T) {
	pool := integerQueuePool(t, "wide_queue")
	ctx := t.Context()
	_, err := pool.Exec(ctx, `INSERT INTO sage.action_queue (finding_id, proposed_sql, action_risk)
		VALUES (NULL, 'maintenance', 'safe'), (2147483647, 'manual', 'high')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	const high = int64(1<<63 - 1)
	_, err = pool.Exec(ctx, `INSERT INTO sage.action_queue (finding_id, proposed_sql, action_risk)
		VALUES ($1, 'review', 'moderate')`, high)
	if err != nil {
		t.Fatalf("bigint link refused: %v", err)
	}
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	var intact bool
	err = pool.QueryRow(ctx, `SELECT count(*) = 3 AND count(finding_id) = 2
		AND min(finding_id) = 2147483647 AND max(finding_id) = $1
		AND bool_and(status = 'pending')
		AND bool_or(finding_id IS NULL AND proposed_sql = 'maintenance')
		AND bool_or(finding_id = 2147483647 AND action_risk = 'high')
		AND to_regclass('sage.idx_action_queue_finding') IS NOT NULL
		AND EXISTS(SELECT FROM sage.schema_migrations WHERE id = 'ddlQueueFindingID')
		AND EXISTS(SELECT FROM pg_trigger WHERE tgrelid='sage.action_queue'::regclass
			AND tgname='record_change_origin' AND tgenabled='O')
		FROM sage.action_queue`, high).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("upgrade lost a link, status, index or receipt: %v %v", intact, err)
	}
}

func queueStep(t *testing.T) string {
	t.Helper()
	last := pinnedMigration(t, 209, "ddlQueueFindingID")
	if last.name != "ddlQueueFindingID" || !strings.Contains(last.sql, "SET LOCAL lock_timeout") {
		t.Fatal("missing bounded queue migration")
	}
	return last.sql
}

func holdingQueue(t *testing.T, pool *pgxpool.Pool, run func()) {
	t.Helper()
	ctx := t.Context()
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Rollback(ctx); err != nil {
			t.Errorf("releasing queue: %v", err)
		}
	}()
	if _, err := lock.Exec(ctx, "LOCK TABLE sage.action_queue IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	run()
}

func TestQueueFindingIDNoRewriteOnRetry(t *testing.T) {
	step := queueStep(t)
	pool := freshSchemaPool(t, "wide_recheck")
	ctx := t.Context()
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	holdingQueue(t, pool, func() {
		check, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := pool.Exec(check, step); err != nil {
			t.Fatalf("took an exclusive lock after upgrade: %v", err)
		}
	})
	pool = integerQueuePool(t, "wide_retry")
	holdingQueue(t, pool, func() {
		check, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		_, err := pool.Exec(check, step)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55P03" {
			t.Fatalf("expected a bounded lock error, got %v", err)
		}
	})
	if _, err := pool.Exec(ctx, step); err != nil {
		t.Fatalf("upgrade after lock release: %v", err)
	}
	var kind string
	err := pool.QueryRow(ctx, `SELECT pg_typeof(finding_id)::text
		FROM (SELECT (NULL::sage.action_queue).finding_id) q`).Scan(&kind)
	if err != nil || kind != "bigint" {
		t.Fatalf("unexpected column type %s: %v", kind, err)
	}
}

func TestQueueFindingIDRefusesUnknownShape(t *testing.T) {
	pool := integerQueuePool(t, "unexpected_queue")
	ctx := t.Context()
	_, err := pool.Exec(ctx,
		"ALTER TABLE sage.action_queue ALTER COLUMN finding_id TYPE text")
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, queueStep(t))
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "42804" ||
		!strings.Contains(pg.Message, "sage.action_queue.finding_id") {
		t.Fatalf("unexpected type should fail with repair context, got %v", err)
	}
}
