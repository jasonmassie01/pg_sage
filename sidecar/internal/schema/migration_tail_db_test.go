package schema

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The schema lock serializes Bootstrap. Queue lock contention is exercised in
// TestQueueFindingIDNoRewriteOnRetry. Reconnect with a new application pool
// to rule out a process-local snapshot masking lost history on the second boot.
func TestMigrationTailPreservesDecisionHistoryAcrossRestart(t *testing.T) {
	pool := newPool(t, "tail_history")
	ctx := t.Context()
	// Build the schema as it was immediately before the queue and plan
	// migrations. Reversing only their columns leaves later triggers behind.
	steps := migrationSteps()
	requireMigrationOrder(t, steps, 209, "ddlQueueFindingID", "ddlPlanActionOrdinals")
	if _, err := pool.Exec(ctx, fullSchemaDDL); err != nil {
		t.Fatalf("stage base schema: %v", err)
	}
	ledger := withMigrationLedger(ctx, &migrationLedger{})
	if _, err := runMigrationSteps(ledger, pool, steps[:209]); err != nil {
		t.Fatalf("stage previous schema: %v", err)
	}
	history := populateTailHistory(t, pool)
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	history.check(t, pool)
	cfg := pool.Config()
	pool.Close()

	next, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("reopen migrated database: %v", err)
	}
	defer next.Close()
	if err := Bootstrap(ctx, next); err != nil {
		t.Fatalf("restart after upgrade: %v", err)
	}
	history.check(t, next)
}

type tailHistory struct {
	action, queue, plan, step, actor int64
}

func populateTailHistory(t *testing.T, pool *pgxpool.Pool) tailHistory {
	t.Helper()
	ctx := t.Context()
	var h tailHistory
	h.plan, h.step = modesPlan(t, ctx, pool, "prior-decision")
	err := pool.QueryRow(ctx, `WITH a AS (
			INSERT INTO sage.action_log(action_type,sql_executed,outcome)
			VALUES ('prior_action','SELECT 1','success') RETURNING id
		)
		INSERT INTO sage.action_queue(proposed_sql,action_risk,status,action_log_id,finding_id)
		SELECT 'SELECT 1','safe','approved',id,2147483647 FROM a RETURNING action_log_id,id`).
		Scan(&h.action, &h.queue)
	if err != nil {
		t.Fatalf("seed linked action: %v", err)
	}
	_, err = pool.Exec(ctx, `WITH s AS (
			UPDATE sage.plan_step SET queue_id=$1, action_log_id=$2 WHERE id=$3 RETURNING plan_id
		)
		INSERT INTO sage.plan_approval(plan_id, plan_hash, approver_user_id, mode, via, up_to_ordinal)
		SELECT plan_id, repeat('a', 64), 7, 'up_to', 'ui', 1 FROM s`, h.queue, h.action, h.step)
	if err != nil {
		t.Fatalf("seed previous decision: %v", err)
	}
	err = pool.QueryRow(ctx, `WITH u AS (
			INSERT INTO sage.users(email,password) VALUES('tail@example.invalid','x') RETURNING id
		)
		INSERT INTO sage.inbox_database_seen(user_id, identity_hash, seen_at)
		SELECT id, decode(repeat('12',32),'hex'), '2026-12-01T00:00:00Z' FROM u
		RETURNING user_id`).Scan(&h.actor)
	if err != nil {
		t.Fatalf("seed visit: %v", err)
	}
	return h
}

func (h tailHistory) check(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var intact bool
	err := pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*)=2 FROM sage.schema_migrations
		 WHERE id IN ('ddlQueueFindingID','ddlPlanActionOrdinals'))
		AND EXISTS (SELECT FROM sage.plan_step s
			JOIN sage.plan_approval p ON p.plan_id=s.plan_id
			JOIN sage.action_queue q ON q.id=s.queue_id
			JOIN sage.action_log a ON a.id=s.action_log_id AND q.action_log_id=a.id
			WHERE s.id=$1 AND s.ordinal=1 AND p.plan_id=$2
			AND p.mode='up_to' AND p.up_to_ordinal=1 AND p.action_ordinals IS NULL
			AND p.approver_user_id=7 AND p.plan_hash=repeat('a',64) AND p.voided_at IS NULL
			AND q.id=$3 AND q.finding_id=2147483647 AND q.status='approved'
			AND pg_typeof(q.finding_id)='bigint'::regtype AND a.id=$4 AND a.outcome='success')
		AND EXISTS (SELECT FROM sage.inbox_database_seen v
			JOIN sage.users u ON u.id=v.user_id
			WHERE u.id=$5 AND u.inbox_seen_at IS NULL AND v.database_id IS NULL
			AND v.identity_hash=decode(repeat('12',32),'hex')
			AND v.seen_at='2026-12-01T00:00:00Z')`,
		h.step, h.plan, h.queue, h.action, h.actor).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("decision, action links or scoped visit lost: intact=%t err=%v", intact, err)
	}
}

func TestActionOrdinalMigrationRejectsInvalidGrants(t *testing.T) {
	pool := freshSchemaPool(t, "bounded_grants")
	ctx := t.Context()
	id, _ := modesPlan(t, ctx, pool, "ordinal-bounds")
	const insert = `INSERT INTO sage.plan_approval
		(plan_id, plan_hash, approver_user_id, mode, action_ordinals)
		VALUES ($1, repeat('a',64), 7, $2, $3::integer[])`
	for _, input := range []struct{ mode, actions string }{
		{"step", "{}"}, {"step", "{0}"}, {"step", "{51}"}, {"step", "{1,NULL}"},
		{"all", "{1}"}, {"step", "{{1},{2}}"},
		{"step", "{" + strings.Repeat("1,", 50) + "1}"}, // 51 entries, all within range
	} {
		_, err := pool.Exec(ctx, insert, id, input.mode, input.actions)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23514" {
			t.Fatalf("expected check violation for %v, got %v", input, err)
		}
	}
	actions := make([]int32, 50)
	for i := range actions {
		actions[i] = int32(i + 1)
	}
	var bounds bool
	err := pool.QueryRow(ctx, insert+` RETURNING action_ordinals=ARRAY(SELECT generate_series(1,50))`,
		id, "step", actions).Scan(&bounds)
	if err != nil || !bounds {
		t.Fatalf("full inclusive ordinal range lost: stored=%t err=%v", bounds, err)
	}
}
