package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
	"github.com/pg-sage/sidecar/internal/verify"
)

// AT-EXEC-2 begins at restart. The interrupted action is the input. Only the
// production monitor can create a recovery card, through the normal gate.
func TestReviewWithheldRestoreFromInterruptedMonitorHTTP(t *testing.T) {
	ctx := t.Context()
	fx := newRecoveryExecutor(t)
	action := seedInterruptedDrop(t, fx)
	if err := executor.SetEmergencyStop(ctx, fx.pool, true, "fixture"); err != nil {
		t.Fatal(err)
	}
	fx.exec.RunCycle(ctx, false)
	awaitRegressedDrop(t, fx, action)
	fx.exec.RunCycle(ctx, false) // The ordinary stale-finding sweep must preserve it.
	q := store.NewActionStore(fx.pool)
	items, err := q.ListPendingByFinding(ctx, fx.findingID)
	key := fmt.Sprintf("restore_dropped_index:action:%d", action)
	if err != nil || len(items) != 1 || items[0].IdentityKey != key ||
		items[0].ActionType != executor.ActionTypeRestoreDroppedIndex ||
		items[0].ProposedSQL != restoreOperation || items[0].ID <= 0 {
		t.Fatalf("recovery after restart: %+v %v", items, err)
	}
	fx.queueID = items[0].ID
	h := fx.router(t, operatorUser())
	path := fmt.Sprintf("/api/v1/approvals/%d", fx.queueID)
	hash := readRecoveryCard(t, h, path, false)
	post := path + "/approve?database=orders"
	code, body := cardCall(t, h, http.MethodPost, post, map[string]any{"card_hash": hash})
	if code != http.StatusConflict || body["executed"] == true {
		t.Fatalf("approval during stop: %d %+v", code, body)
	}
	checkRecoveryState(t, fx, action, false)
	if err = executor.SetEmergencyStop(ctx, fx.pool, false, "fixture"); err != nil {
		t.Fatal(err)
	}
	hash = readRecoveryCard(t, h, path, true)
	approveRecoveryOnce(t, h, post, hash, action)
	checkRecoveryState(t, fx, action, true)
}

func newRecoveryExecutor(t *testing.T) *cardFixture {
	t.Helper()
	// A separate database keeps this test's stop and recovery decisions isolated.
	fx := &cardFixture{pool: auditPool(t, "review_recovery_chain")}
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "advisory"
	cfg.Trust.MaintenanceWindow = "always"
	fx.exec = executor.New(fx.pool, cfg, time.Now().Add(-90*24*time.Hour),
		func(_ string, format string, args ...any) { t.Logf(format, args...) })
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := fx.exec.Shutdown(ctx); err != nil {
			t.Errorf("stop monitor: %v", err)
		}
	})
	if err := fx.exec.EnableStandingPolicy(t.Context(), "unattended", nil); err != nil {
		t.Fatal(err)
	}
	fx.exec.WithActionStore(store.NewActionStore(fx.pool), "auto")
	fx.mgr = fleet.NewManager(cfg)
	fx.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: fx.pool,
		Executor: fx.exec, Status: &fleet.InstanceStatus{}})
	return fx
}

const restoreOperation = "CREATE INDEX CONCURRENTLY restore_idx ON public.restore_orders " +
	"USING btree (id)"

const interruptedBaseline = `{
 "predicted_effect":{"class":"index_drop","method":"rule","metric":"mean_exec_time",
  "target_queryids":[63001],"expected_change_pct":0},
 "target_queryids":[63001],
 "verify_baseline":{"63001":{"calls":600,"mean_ns":10000000,"stderr_ns":50000,"buckets":30}}
}`

func seedInterruptedDrop(t *testing.T, fx *cardFixture) int64 {
	t.Helper()
	ctx := t.Context()
	if _, err := fx.pool.Exec(ctx, `CREATE TABLE public.restore_orders (id integer);
 CREATE INDEX restore_idx ON public.restore_orders USING btree (id)`); err != nil {
		t.Fatal(err)
	}
	var original string
	err := fx.pool.QueryRow(ctx, `SELECT pg_get_indexdef('public.restore_idx'::regclass)`).
		Scan(&original)
	if err != nil || original == "" {
		t.Fatalf("missing original definition: %q %v", original, err)
	}
	const drop = "DROP INDEX CONCURRENTLY public.restore_idx"
	if _, err = fx.pool.Exec(ctx, drop); err != nil {
		t.Fatal(err)
	}
	err = fx.pool.QueryRow(ctx, `INSERT INTO sage.findings(category,severity,object_type,
 object_identifier,title,detail,recommended_sql,rollback_sql,status,acted_on_at,resolved_at)
 VALUES ('unused_index','warning','index','public.restore_idx','Unused index','{}',
  $1,$2,'resolved',now(),now()) RETURNING id`, drop, original).Scan(&fx.findingID)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	err = fx.pool.QueryRow(ctx, `INSERT INTO sage.action_log(action_type,finding_id,
 sql_executed,rollback_sql,outcome,executed_at,before_state)
 VALUES ('drop_index',$1,$2,$3,'interrupted',now()-interval '2 hours',$4::jsonb)
 RETURNING id`, fx.findingID, drop, original, interruptedBaseline).Scan(&id)
	if err != nil || id <= 0 {
		t.Fatalf("interrupted drop: %d %v", id, err)
	}
	if _, err = fx.pool.Exec(ctx, `UPDATE sage.findings SET action_log_id=$2 WHERE id=$1`,
		fx.findingID, id); err != nil {
		t.Fatal(err)
	}
	seedRecoveryWorkload(t, fx, id)
	return id
}

func seedRecoveryWorkload(t *testing.T, fx *cardFixture, id int64) {
	t.Helper()
	// 40 calls a minute at 30 ms vs a frozen 10 ms baseline, with small jitter.
	tag, err := fx.pool.Exec(t.Context(), `INSERT INTO sage.query_store
 (captured_at,queryid,calls,total_exec_time,mean_exec_time)
 SELECT executed_at+interval '1 second'+make_interval(mins=>n),63001,1000+40*n,
  30000+1200*n+20*(n%3),(30000+1200*n+20*(n%3))::float8/(1000+40*n)
 FROM sage.action_log CROSS JOIN generate_series(0,110)n WHERE id=$1`, id)
	if err != nil || tag.RowsAffected() != 111 {
		t.Fatalf("post-drop telemetry: %v %v", tag, err)
	}
}

func awaitRegressedDrop(t *testing.T, fx *cardFixture, action int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	outcomes := verify.NewOutcomeStore(fx.pool)
	for {
		o, err := outcomes.Get(ctx, action)
		if !errors.Is(err, verify.ErrOutcomeNotFound) {
			if err != nil || o.Verdict != verify.OutcomeRegressed ||
				o.Class != verify.ClassIndexDrop || o.ActionLogID != action {
				t.Fatalf("expected measured regression: %+v %v", o, err)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no drop verdict: %v", ctx.Err())
		case <-tick.C:
		}
	}
}

func readRecoveryCard(t *testing.T, h http.Handler, path string, eligible bool) string {
	t.Helper()
	code, body := cardCall(t, h, http.MethodGet, path+"?database=orders", nil)
	card, _ := body["card"].(map[string]any)
	hash, _ := card["card_hash"].(string)
	if code != http.StatusOK || body["eligible"] != eligible || card["status"] != "pending" ||
		card["action_type"] != executor.ActionTypeRestoreDroppedIndex ||
		card["sql"] != restoreOperation || hash == "" {
		t.Fatalf("restore card: %d %+v", code, body)
	}
	return hash
}

func approveRecoveryOnce(t *testing.T, h http.Handler, post, hash string, action int64) {
	t.Helper()
	code, body := cardCall(t, h, http.MethodPost, post, map[string]any{"card_hash": hash + "x"})
	if code != http.StatusConflict || body["code"] != "content_changed" {
		t.Fatalf("changed restore hash: %d %+v", code, body)
	}
	var group sync.WaitGroup
	var codes [2]int
	var replies [2]map[string]any
	for i := range codes {
		group.Go(func() {
			codes[i], replies[i] = cardCall(t, h, http.MethodPost, post,
				map[string]any{"card_hash": hash})
		})
	}
	group.Wait()
	winner := 0
	if codes[0] != http.StatusOK {
		winner = 1
	}
	body = replies[winner]
	if codes[winner] != http.StatusOK || codes[1-winner] != http.StatusConflict ||
		body["executed"] != true || body["ok"] != true || body["action_log_id"] != float64(action) ||
		body["verification_status"] != "verified" {
		t.Fatalf("competing restore approvals: %v %+v", codes, replies)
	}
}

func checkRecoveryState(t *testing.T, fx *cardFixture, action int64, restored bool) {
	t.Helper()
	var resolved, valid, absent bool
	// This fixture has its own database. Include starts and ambiguous attempts,
	// even if a duplicate has no settled action id or points at a different source.
	var attempts, total int
	var outcome string
	err := fx.pool.QueryRow(t.Context(), `SELECT f.status='resolved' AND f.action_log_id=a.id,
 a.outcome,EXISTS(SELECT FROM pg_index WHERE indexrelid=to_regclass('public.restore_idx')
 AND indisvalid AND indrelid='public.restore_orders'::regclass
 AND pg_get_indexdef(indexrelid)=
  'CREATE INDEX restore_idx ON public.restore_orders USING btree (id)'),
 to_regclass('public.restore_idx') IS NULL,
 (SELECT count(*) FROM sage.execution_attempt x WHERE x.effect_kind='recovery'
  AND x.source_action_id=a.id AND x.action_id=a.id AND x.state='recorded'
  AND x.pre_state ? 'proposal'),
 (SELECT count(*) FROM sage.execution_attempt WHERE effect_kind='recovery')
 FROM sage.action_log a JOIN sage.findings f ON f.id=a.finding_id WHERE a.id=$1`,
		action).Scan(&resolved, &outcome, &valid, &absent, &attempts, &total)
	if err != nil || !resolved || valid != restored || absent == restored {
		t.Fatalf("resolved=%t valid=%t outcome=%s err=%v", resolved, valid, outcome, err)
	}
	if total != attempts {
		t.Fatalf("unexpected recovery attempts: total=%d recorded for source=%d", total, attempts)
	}
	row, err := store.NewActionStore(fx.pool).GetByID(t.Context(), fx.queueID)
	if err != nil || row == nil {
		t.Fatalf("missing restore: %v", err)
	}
	if !restored {
		if outcome != "rollback_withheld" || row.Status != "pending" || row.DecidedBy != nil ||
			attempts != 0 {
			t.Fatalf("wrong withheld state: %s %+v", outcome, row)
		}
		return
	}
	if attempts != 1 || outcome != "rolled_back" || row.Status != "executed" ||
		row.VerificationStatus != "verified" || row.ActionLogID == nil ||
		*row.ActionLogID != action || row.DecidedBy == nil || *row.DecidedBy != operatorUser().ID {
		t.Fatalf("settled attempts=%d outcome=%s row=%+v", attempts, outcome, row)
	}
}
