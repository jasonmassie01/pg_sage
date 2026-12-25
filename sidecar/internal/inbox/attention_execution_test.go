package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
)

const attentionInsert = `INSERT INTO sage.execution_attempt
 (database_name,effect_kind,state,operation,inverse,idempotency_key,content_hash,
  pre_state,source_action_id,started_at)
 VALUES($1,$2,$3,$4,'PRIVATE_TEST_INVERSE',$5,'PRIVATE_TEST_HASH',
 '{"source_sql":"PRIVATE_TEST_FWD","stored_inverse":"PRIVATE_TEST_BACK"}',$6,
 now()-$7::interval) RETURNING id`

func insertAttention(t *testing.T, p *pgxpool.Pool, db, kind, op, age string, source any) int64 {
	t.Helper()
	return scalarInt(t, p, attentionInsert, db, kind, "indeterminate", op,
		fmt.Sprintf("%s-%s-%s", db, kind, age), source, age)
}

func attentionSvc(inst *fleet.DatabaseInstance) *Service {
	m := fleet.NewManager(config.DefaultConfig())
	m.RegisterInstance(inst)
	return &Service{Sources: FleetSources(m, nil), Attention: AttentionSources(m, m)}
}

func readAttention(t *testing.T, svc *Service, db string) Result {
	t.Helper()
	return svc.List(t.Context(), Request{Databases: []string{db}, Kinds: []Kind{KindAdvice}})
}

func TestAttentionExecutionCrashScopeAndSettlement(t *testing.T) {
	p := inboxDB(t, "attention_recover")
	db := config.StandaloneAlias("orders & tax")
	i := &fleet.DatabaseInstance{Name: db, Pool: p}
	id := insertAttention(t, p, db, "finding", "PRIVATE_TEST_OP", "7 minutes", nil)
	insertAttention(t, p, "different", "finding", "PRIVATE_TEST_OP", "9 hours", nil)
	insertAttention(t, p, db, "finding", "DELETE FROM jobs", "2 minutes", nil)
	insertAttention(t, p, db, "finding", "CREATE INDEX CONCURRENTLY j ON jobs (id)", "1 hour", nil)
	for range 2 {
		// A fresh service has only the durable fence, with no approval response or action receipt.
		got := readAttention(t, attentionSvc(i), db)
		if got.LowerBound || got.Total != 1 || len(got.Items) != 1 {
			t.Fatalf("want one lost acknowledgment, got %d %v", got.Total, got.Errors)
		}
		it := got.Items[0]
		a := it.Attention
		if a == nil || a.AttemptID != fmt.Sprint(id) || a.State != "indeterminate" ||
			a.Task != "recover" || it.Actionable || it.DueAt == nil ||
			it.DueAt.Sub(it.CreatedAt) != 6*time.Minute || it.Risk != RiskHigh ||
			it.Href != "#/actions?tab=executed&database="+db ||
			!strings.Contains(it.Why, "activity") || !strings.Contains(it.Why, "identity") ||
			!strings.Contains(it.Why, "action") {
			t.Fatal("lost execution identity, grace, link or next evidence check")
		}
	}
	mustExec(t, p, `UPDATE sage.execution_attempt SET state='recorded',
 action_id=321,settled_at=now() WHERE id=$1`, id)
	if got := readAttention(t, attentionSvc(i), db); got.Total != 0 || got.LowerBound {
		t.Fatal("a settled attempt remained actionable or unread")
	}
}

func TestAttentionExecutionThresholdAndClassBoundaries(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Safety.DDLTimeoutSeconds = 90
	cfg.Safety.IndexBuildTimeoutSeconds = 600
	e := executor.New(nil, cfg, time.Now(), func(string, string, ...any) {})
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		sql     string
		seconds int
	}{
		{"VACUUM FULL public.jobs", 150},
		{"CREATE INDEX CONCURRENTLY j ON public.jobs (id)", 660},
	} {
		due := at.Add(time.Duration(tc.seconds) * time.Second)
		for _, delta := range []time.Duration{-1, 0, 1} {
			a := openAttempt{started: at, operation: tc.sql}
			if a.overdue(e, due.Add(delta)) != (delta > 0) {
				t.Errorf("bad cutoff at %d seconds offset %v", tc.seconds, delta)
			}
		}
	}
}

func TestAttentionExecutionActionProofAndNoUnrelatedLink(t *testing.T) {
	p := inboxDB(t, "attention_proof")
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: p})
	action := scalarInt(t, p, `INSERT INTO sage.action_log
 (action_type,sql_executed,rollback_sql,executed_at) VALUES
 ('create_index','PRIVATE_TEST_FWD','PRIVATE_TEST_BACK',now()-interval '3 days')
 RETURNING id`)
	insertAttention(t, p, "orders", "recovery", "PRIVATE_TEST_OP", "8 hours", action)
	assert := func(link bool) {
		t.Helper()
		r := readAttention(t, svc, "orders")
		if r.Total != 1 || r.LowerBound || r.Items[0].Attention == nil {
			t.Fatalf("recovery source count %d errors %v", r.Total, r.Errors)
		}
		item := r.Items[0]
		data, err := json.Marshal(item)
		if err != nil || strings.Contains(string(data), "PRIVATE_TEST_") ||
			strings.Contains(item.Href, "action=") != link ||
			item.Attention.SourceActionID != fmt.Sprint(action) || item.Actionable {
			t.Error("unverified action linked, lost source or leaked sensitive data")
		}
	}
	assert(true)
	mustExec(t, p, `UPDATE sage.action_log SET database_id=32 WHERE id=$1`, action)
	assert(false)
	mustExec(t, p, `UPDATE sage.action_log SET database_id=NULL,sql_executed='other'
 WHERE id=$1`, action)
	assert(false)
	mustExec(t, p, `DELETE FROM sage.action_log WHERE id=$1`, action)
	assert(false)
}

func TestAttentionExecutionCutoffAndConcurrentReaders(t *testing.T) {
	p := inboxDB(t, "attention_cap")
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: p})
	mustExec(t, p, `INSERT INTO sage.execution_attempt
 (database_name,effect_kind,state,operation,inverse,idempotency_key,content_hash,
  pre_state,started_at) SELECT 'orders','PRIVATE_TEST_KIND','indeterminate',
 'PRIVATE_TEST_OP','X','n'||n,'h','{}',now()-interval '4 days'
 FROM generate_series(1,200)n`)
	if r := readAttention(t, svc, "orders"); r.Total != 200 || r.LowerBound || r.Truncated {
		t.Fatalf("cap should be inclusive, got %d %v", r.Total, r.Errors)
	}
	id := scalarInt(t, p, attentionInsert, "orders", "recovery", "executed_but_unrecorded",
		"PRIVATE_TEST_OP", "unique", nil, "5 hours")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			r := readAttention(t, svc, "orders")
			if r.Total != 200 || !r.Truncated || !r.LowerBound || len(r.Errors) != 0 ||
				r.Items[0].Attention == nil || r.Items[0].Attention.AttemptID != fmt.Sprint(id) {
				t.Errorf("confirmed recording failure buried before cap, count=%d", r.Total)
			}
			raw, err := json.Marshal(r)
			if err != nil || strings.Contains(string(raw), "PRIVATE_TEST_") {
				t.Error("free-form effect kind or private operation reached the browser")
			}
		})
	}
	wg.Wait()
	if n := scalarInt(t, p, `SELECT count(*) FROM sage.execution_attempt
 WHERE action_id IS NULL AND settled_at IS NULL`); n != 201 {
		t.Errorf("readers altered the fence, remaining=%d", n)
	}
}

type swappingInventory struct {
	before, after *fleet.DatabaseInstance
	reads         atomic.Int32
}

func (s *swappingInventory) GetInstance(db string) *fleet.DatabaseInstance {
	if db != s.before.Name || s.reads.Add(1) > 1 {
		return s.after
	}
	return s.before
}

func TestAttentionExecutionReplacementDoesNotLeakStaleWork(t *testing.T) {
	p := inboxDB(t, "attention_replaced")
	insertAttention(t, p, "orders", "finding", "PRIVATE_TEST_OP", "3 days", nil)
	first := &fleet.DatabaseInstance{Name: "orders", Pool: p, DatabaseID: 91}
	old := fleet.NewManager(config.DefaultConfig())
	old.RegisterInstance(first)
	fresh := &fleet.DatabaseInstance{Name: "orders", Pool: p, DatabaseID: 92}
	live := &swappingInventory{before: first, after: fresh}
	svc := &Service{Sources: FleetSources(old, nil), Attention: AttentionSources(old, live)}
	r := readAttention(t, svc, "orders")
	if r.Total != 0 || !r.LowerBound || len(r.Errors) == 0 || live.reads.Load() < 2 {
		t.Fatalf("replacement served the retired runtime or looked healthy: %d %v", r.Total, r.Errors)
	}
}

func TestAttentionExecutionPermissionFailureIsPartial(t *testing.T) {
	p := inboxDB(t, "attention_permission")
	mustExec(t, p, `GRANT USAGE ON SCHEMA sage TO pg_read_all_settings;
 GRANT SELECT ON ALL TABLES IN SCHEMA sage TO pg_read_all_settings;
 REVOKE SELECT ON sage.execution_attempt FROM PUBLIC,pg_read_all_settings`)
	insertAttention(t, p, "orders", "finding", "PRIVATE_TEST_OP", "1 day", nil)
	cfg := p.Config()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, `SET ROLE pg_read_all_settings`)
		return err
	}
	limited, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(limited.Close)
	mgr := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: limited})
	r := readAttention(t, mgr, "orders")
	raw, err := json.Marshal(r)
	if err != nil || r.Total != 0 || !r.LowerBound || len(r.Errors) != 1 ||
		r.Errors[0].Database != "orders" || strings.Contains(string(raw), "PRIVATE_TEST_") {
		t.Fatalf("unreadable source reported exact or leaked details: %d %v", r.Total, r.Errors)
	}
}
