package retention

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

// Test the actual row purge. Authored SQL below is fixture text and never
// dispatched. Executor tests separately assert the same shapes on live DDL.
type cooldownReceipt struct{ action, attempt int64 }

func ageCooldownReceipt(t *testing.T, ctx context.Context, kind, outcome string,
	ageMinutes int) cooldownReceipt {
	t.Helper()
	op, state, pre := "VACUUM public.sales", "recorded", "{}"
	switch kind {
	case "analyze":
		op = "ANALYZE public.sales"
		pre = `{"analyze_admission":{"database_oid":23,"table_oid":42}}`
	case "create_statistics":
		op = "CREATE STATISTICS public.sage_stx_sales ON a,b FROM public.sales"
		pre = `{"effect_target":{"statistics":{"database_oid":23,"table_oid":42}}}`
	}
	if outcome == "failed" {
		state = "failed"
	}
	action := insertID(t, ctx, `INSERT INTO sage.action_log
   (executed_at,action_type,sql_executed,outcome)
   VALUES (now()-make_interval(mins=>$1),$2,$3,$4) RETURNING id`, ageMinutes, kind, op, outcome)
	attempt := insertID(t, ctx, `INSERT INTO sage.execution_attempt
   (database_name,content_hash,idempotency_key,operation,inverse,pre_state,
    state,action_id,started_at,settled_at)
   VALUES (current_database(),$1,$1,$2,'',$3::jsonb,$4,$5,
     now()-make_interval(mins=>$6),now()-make_interval(mins=>$6)) RETURNING id`,
		uniqueTag("cooldown"), op, pre, state, action, ageMinutes)
	t.Cleanup(func() {
		_, err := testPool.Exec(ctx, "DELETE FROM sage.execution_attempt WHERE id=$1", attempt)
		if err != nil {
			t.Errorf("clean attempt: %v", err)
		}
		if _, err := testPool.Exec(ctx, "DELETE FROM sage.action_log WHERE id=$1", action); err != nil {
			t.Errorf("clean action: %v", err)
		}
	})
	return cooldownReceipt{action, attempt}
}

func (r cooldownReceipt) require(t *testing.T, ctx context.Context, want bool) {
	t.Helper()
	var action, attempt bool
	err := testPool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.action_log WHERE id=$1),
    EXISTS(SELECT FROM sage.execution_attempt WHERE id=$2)`, r.action, r.attempt).
		Scan(&action, &attempt)
	if err != nil || action != want || attempt != want {
		t.Errorf("receipt %+v action=%v attempt=%v want both=%v err=%v", r, action, attempt, want, err)
	}
}

func purgeCooldownReceipts(t *testing.T, ctx context.Context, cfg *config.Config) {
	t.Helper()
	c := New(testPool, cfg, func(level, msg string, args ...any) {
		if level == "ERROR" {
			t.Errorf(msg, args...)
		}
	})
	stats := newRunStats()
	for _, r := range purgeRules(cfg) {
		if r.table != "action_log" && r.table != "execution_attempt" {
			continue
		}
		if !c.purge(ctx, r, &stats, time.Now().Add(time.Minute)) {
			t.Fatalf("purge of %s failed to finish", r.table)
		}
	}
}

// One-day retention and a 30h05m cooldown leave only a narrow overlap.
// Two consecutive sweeps must retain both halves of every live receipt,
// purge expired and unrelated records, and release work on config change.
// Rules are immutable per sweep. The cleaner serializes calls on its one
// test connection, so concurrent workers are exercised in executor tests.
func TestRetentionAnalyzeCooldown(t *testing.T) {
	_, ctx := requireDB(t)
	cfg := allDays(1)
	cfg.Tuner.AnalyzeCooldownMinutes = 30*60 + 5
	keep := []cooldownReceipt{
		ageCooldownReceipt(t, ctx, "analyze", "success", 30*60),
		ageCooldownReceipt(t, ctx, "analyze", "monitoring", 30*60),
		ageCooldownReceipt(t, ctx, "create_statistics", "rolled_back", 30*60),
	}
	expire := []cooldownReceipt{
		ageCooldownReceipt(t, ctx, "analyze", "success", 30*60+10),
		ageCooldownReceipt(t, ctx, "create_statistics", "success", 30*60+10),
		ageCooldownReceipt(t, ctx, "analyze", "failed", 30*60),
		ageCooldownReceipt(t, ctx, "vacuum", "success", 30*60),
	}
	for range 2 {
		purgeCooldownReceipts(t, ctx, cfg)
		for _, r := range keep {
			r.require(t, ctx, true)
		}
		for _, r := range expire {
			r.require(t, ctx, false)
		}
	}
	cfg.Tuner.AnalyzeCooldownMinutes = 0
	purgeCooldownReceipts(t, ctx, cfg)
	for _, r := range keep {
		r.require(t, ctx, false)
	}
}

func TestRetentionAnalyzeCooldownKeepsConfiguredWindow(t *testing.T) {
	_, ctx := requireDB(t)
	cfg := allDays(0)
	cfg.Tuner.AnalyzeCooldownMinutes = 60
	cold := ageCooldownReceipt(t, ctx, "analyze", "success", 2*24*60)
	purgeCooldownReceipts(t, ctx, cfg)
	cold.require(t, ctx, true)
	cfg.Retention.ActionsDays = 3
	purgeCooldownReceipts(t, ctx, cfg)
	cold.require(t, ctx, true)
	cfg.Retention.ActionsDays = 1
	cfg.Tuner.AnalyzeCooldownMinutes = -1
	purgeCooldownReceipts(t, ctx, cfg)
	cold.require(t, ctx, false)
}

func TestRetentionAnalyzeCooldownDefaultRules(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Retention.ActionsDays != 365 || cfg.Tuner.AnalyzeCooldownMinutes != 60 {
		t.Fatalf("default days=%d cooldown=%d",
			cfg.Retention.ActionsDays, cfg.Tuner.AnalyzeCooldownMinutes)
	}
	found := 0
	for _, r := range purgeRules(cfg) {
		if r.table != "action_log" && r.table != "execution_attempt" {
			continue
		}
		found++
		if r.days != 365 || strings.Contains(purgeSQL(r, "sage."+r.table, batchSize), "$2") {
			t.Fatalf("default receipt purge should use its standard day window: %+v", r)
		}
	}
	if found != 2 {
		t.Fatalf("found %d receipt rules, want two", found)
	}
}

func TestRetentionAnalyzeCooldownUnresolved(t *testing.T) {
	_, ctx := requireDB(t)
	cfg := allDays(1)
	cfg.Tuner.AnalyzeCooldownMinutes = 48 * 60
	for _, state := range []string{"indeterminate", "executed_but_unrecorded"} {
		id := insertID(t, ctx, `INSERT INTO sage.execution_attempt
   (database_name,content_hash,idempotency_key,operation,inverse,pre_state,state,started_at)
   VALUES(current_database(),$1,$1,'ANALYZE public.sales','','{}',$2,now()-interval '7 days')
   RETURNING id`, uniqueTag("open"), state)
		t.Cleanup(func() {
			_, err := testPool.Exec(ctx, "DELETE FROM sage.execution_attempt WHERE id=$1", id)
			if err != nil {
				t.Errorf("cleanup open attempt: %v", err)
			}
		})
		purgeCooldownReceipts(t, ctx, cfg)
		n := countWhere(t, ctx, `SELECT count(*) FROM sage.execution_attempt
    WHERE id=$1 AND state=$2 AND action_id IS NULL`, id, state)
		if n != 1 {
			t.Errorf("aged out unresolved %s attempt %d", state, id)
		}
	}
}
