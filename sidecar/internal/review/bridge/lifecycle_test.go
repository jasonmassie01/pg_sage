package bridge_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
	"github.com/pg-sage/sidecar/internal/verify"
)

type fixture struct {
	*coordinator.Coordinator
	id       int64
	revision string
	store    *cp.Store
}

func review(t *testing.T) *fixture {
	return scoped(t, "")
}

func scoped(t *testing.T, alias string) *fixture {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "review_bridge"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err = schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Review.DeepReview.Enabled = true
	cfg.Trust.Level = "advisory"
	cfg.Safety.DDLTimeoutSeconds = 60
	cfg.Verify.WindowMinutes = 5
	c := &coordinator.Coordinator{Pool: pool, Config: cfg, Owner: "leader",
		Platform: "postgres", Version: "17"}
	f := &fixture{Coordinator: c, store: cp.NewStore(pool).WithReviewPilot(true)}
	err = pool.QueryRow(ctx, `INSERT INTO sage.review_run(database_name,kind,rubric_version,
  status,finished_at) VALUES(coalesce(nullif($1,''),current_database()),'review','v1','done',now())
  RETURNING id,database_name`, alias).Scan(&f.id, &c.Database)
	if err != nil {
		t.Fatal(err)
	}
	seed.Operator(t, pool)
	seed.Regression(t, pool)
	if err = c.Run(ctx, rubric.Outcome{RunID: f.id}); err != nil {
		t.Fatal(err)
	}
	v, err := coordinator.Latest(ctx, pool, c.Database)
	if err != nil || v == nil || v.State != "concluded" || v.Discovery.Pilot == nil ||
		v.Discovery.Pilot.Proposal == nil {
		t.Fatalf("pilot %+v %v", v, err)
	}
	f.revision = v.Discovery.Pilot.Revision
	cfg.Review.DeepReview.ProposalsEnabled = true
	return f
}

func (f *fixture) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := f.Pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) assertIdle(t *testing.T, plans int) {
	t.Helper()
	var idle bool
	err := f.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM sage.plan)=$1
   AND NOT EXISTS(SELECT FROM sage.plan_approval WHERE voided_at IS NULL)
   AND NOT EXISTS(SELECT FROM sage.action_log) AND NOT EXISTS(SELECT FROM sage.action_queue)
   AND NOT EXISTS(SELECT FROM sage.execution_attempt)
   AND to_regclass('public.pilot_ops_region') IS NULL`, plans).Scan(&idle)
	if err != nil || !idle {
		t.Fatalf("expected %d inert plan(s): %v %v", plans, idle, err)
	}
}

func (f *fixture) propose(t *testing.T) *bridge.Link {
	t.Helper()
	ctx := context.Background()
	l, err := bridge.Propose(ctx, f.Pool, f.Database, f.id, true)
	if err != nil || l == nil || l.PlanID < 1 || len(l.PlanHash) != 64 || l.Revision != f.revision ||
		l.Expired || !l.ExpiresAt.After(time.Now()) || l.Status != "proposed" || l.ActionID != nil {
		t.Fatalf("pending plan: %+v %v", l, err)
	}
	other, err := bridge.Lookup(ctx, f.Pool, f.Database+"_other", f.id)
	if err != nil || other != nil {
		t.Fatalf("scope leak %+v %v", other, err)
	}
	f.assertIdle(t, 1)
	return l
}

func (f *fixture) approve(t *testing.T, l *bridge.Link) {
	t.Helper()
	a, err := f.store.Approve(context.Background(), l.PlanID, l.PlanHash, 7)
	if err != nil || a.PlanHash != l.PlanHash || a.ApproverUserID != 7 {
		t.Fatalf("approval: %+v %v", a, err)
	}
}

func (f *fixture) recommendation(t *testing.T, title string) recommendation.Recommendation {
	t.Helper()
	var target string
	ctx := context.Background()
	err := f.Pool.QueryRow(ctx, `SELECT object_identifier FROM sage.findings
 WHERE category='missing_index'`).Scan(&target)
	if err != nil {
		t.Fatal(err)
	}
	inverse := seed.DropDDL
	if title == "v2" {
		inverse += ";"
	}
	r, err := recommendation.NewStore(f.Pool).Propose(ctx, recommendation.Proposal{
		DatabaseName: f.Database, Category: "missing_index", Target: target, ObjectType: "index",
		Title: title, ForwardSQL: seed.DDL, InverseSQL: inverse, Severity: "warning",
		Evidence: map[string]any{"ddl": seed.DDL, "source": title}})
	if err != nil || r.Recommendation.ID < 1 || r.Recommendation.FindingID == nil {
		t.Fatalf("recommendation: %+v %v", r, err)
	}
	return r.Recommendation
}

func TestApprovalAndMeasurement(t *testing.T) {
	f := review(t)
	r := f.recommendation(t, "optimizer")
	l := f.propose(t)
	ctx := context.Background()
	now := time.Now()
	e := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
	tick := func() {
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	f.assertIdle(t, 1)
	f.approve(t, l)
	tick()
	p, err := f.store.Get(ctx, l.PlanID)
	if err != nil || len(p.Steps) != 1 || p.Steps[0].Runtime.State != cp.StateExecuted {
		t.Fatalf("plan after execution: %+v %v", p, err)
	}
	s := p.Steps[0]
	rt := s.Runtime
	if rt.ActionLogID == nil || rt.ExecutedAt == nil || rt.QueueID == nil {
		t.Fatalf("missing effect: %+v", rt)
	}
	f.assertBinding(t, p, r, l)
	pilotfixture.Measurements(t, f.Pool, *rt.ExecutedAt)
	now = rt.ExecutedAt.Add(35 * time.Minute)
	tick()
	err = verify.NewOutcomeStore(f.Pool).RecordVerdict(ctx, verify.Outcome{
		ActionLogID: *rt.ActionLogID, Verdict: verify.OutcomeImproved, Reason: "generic"})
	if err != nil {
		t.Fatal(err)
	}
	tick()
	tick()
	result, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || result == nil || result.ActionID == nil || *result.ActionID != *rt.ActionLogID ||
		result.Status != "completed" || result.Verdict != "improved" ||
		!bytes.Contains(result.Measurement, []byte("-9223372036854775807")) {
		t.Fatalf("linked effect: %+v %v", result, err)
	}
}

func TestUntrustedReceipt(t *testing.T) {
	f := review(t)
	ctx := context.Background()
	f.exec(t, `UPDATE sage.review_investigation SET discovery=jsonb_set(discovery,
  '{pilot,proposal,sql}','"CREATE INDEX CONCURRENTLY unbound ON public.pilot_ops(region)"');
  UPDATE sage.review_stage_run SET output=(SELECT discovery FROM sage.review_investigation)
  WHERE stage='discovery'`)
	if l, err := bridge.Propose(ctx, f.Pool, f.Database, f.id, true); err == nil || l != nil {
		t.Fatalf("stored SQL not rederived: %+v %v", l, err)
	}
	f.assertIdle(t, 0)
}

func TestExpiredProposal(t *testing.T) {
	f := review(t)
	l := f.propose(t)
	ctx := context.Background()
	f.exec(t, "UPDATE sage.review_proposal SET expires_at=now()")
	stale, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || stale == nil || !stale.Expired || stale.Status != "proposed" {
		t.Fatalf("database expiry before sweep: %+v %v", stale, err)
	}
	if _, err := f.store.Approve(ctx, l.PlanID, l.PlanHash, 7); !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("expired plan admitted: %v", err)
	}
	now := time.Now()
	if err := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	expired, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || expired == nil || expired.Status != "voided" ||
		expired.Reason != "review_expired" {
		t.Fatalf("expiry: %+v %v", expired, err)
	}
	f.assertIdle(t, 1)
}

func TestDriftAfterApproval(t *testing.T) {
	for _, name := range []string{"disabled", "table", "column", "equivalent", "revision", "evidence",
		"expiry", "origin", "database", "approval"} {
		t.Run(name, func(t *testing.T) {
			f := review(t)
			if name == "revision" {
				f.recommendation(t, "v1")
			}
			l := f.propose(t)
			f.approve(t, l)
			database := f.Database
			switch name {
			case "disabled":
				f.Config.Review.DeepReview.ProposalsEnabled = false
			case "table":
				f.exec(t, "DROP TABLE pilot_ops; CREATE TABLE pilot_ops(region text)")
			case "column":
				f.exec(t, "ALTER TABLE pilot_ops ALTER region TYPE varchar(10)")
			case "equivalent":
				f.exec(t, "CREATE INDEX equivalent ON pilot_ops(region)")
			case "revision":
				f.recommendation(t, "v2")
			case "evidence":
				f.exec(t, "UPDATE sage.findings SET rollback_sql=NULL")
			case "expiry":
				f.exec(t, "UPDATE sage.review_proposal SET expires_at=now()")
			case "origin":
				f.exec(t, "UPDATE sage.plan SET origin_ref='changed'")
			case "database":
				database += "_other"
			case "approval":
				f.exec(t, "UPDATE sage.plan_approval SET voided_at=now(),void_reason='revoked'")
			}
			ctx := context.Background()
			now := time.Now()
			if err := pilotfixture.Engine(t, f.Pool, f.Config, database, &now).Tick(ctx); err != nil {
				t.Fatal(err)
			}
			p, err := f.store.Get(ctx, l.PlanID)
			if err != nil || p.Status != cp.StatusVoided {
				t.Fatalf("drift: %+v %v", p, err)
			}
			f.assertIdle(t, 1)
		})
	}
}

func TestLogicalScopeAndRetention(t *testing.T) {
	f := scoped(t, "orders_alias")
	l := f.propose(t)
	ctx := context.Background()
	alias := cp.NewStore(f.Pool).WithReviewPilot(true, "wrong_alias")
	if _, err := alias.Approve(ctx, l.PlanID, l.PlanHash, 7); !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("wrong alias admitted: %v", err)
	}
	f.exec(t, "DELETE FROM sage.review_run")
	if _, err := f.store.Approve(ctx, l.PlanID, l.PlanHash, 7); !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("lost evidence accepted: %v", err)
	}
	retained, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || retained == nil || retained.PlanID != l.PlanID ||
		retained.Revision != l.Revision ||
		retained.Reason != "review_evidence_unavailable" {
		t.Fatalf("lost retention diagnostics: %+v %v", retained, err)
	}
	f.assertIdle(t, 1)
}

func TestPhysicalIdentityMismatch(t *testing.T) {
	f := review(t)
	l := f.propose(t)
	ctx := context.Background()
	f.exec(t, "UPDATE sage.review_proposal SET database_oid=0")
	if got, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id); err == nil || got != nil {
		t.Fatalf("database receipt not checked: %+v %v", got, err)
	}
	if _, err := f.store.Approve(ctx, l.PlanID, l.PlanHash, 7); !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("wrong database admitted: %v", err)
	}
	f.assertIdle(t, 1)
}

func TestPartialGradeAndLateLock(t *testing.T) {
	f := review(t)
	ctx := context.Background()
	f.exec(t, "UPDATE sage.review_run SET status='partial'")
	got, err := bridge.Propose(ctx, f.Pool, f.Database, f.id, true)
	if got != nil || err == nil ||
		!bytes.Contains([]byte(err.Error()), []byte("partial rubric evidence")) {
		t.Fatalf("partial grade not diagnosed: %+v %v", got, err)
	}
	f.assertIdle(t, 0)
	f.exec(t, "UPDATE sage.review_run SET status='done'")
	l := f.propose(t)
	p, err := f.store.Get(ctx, l.PlanID)
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("step missing: %+v %v", p, err)
	}
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, "LOCK TABLE pilot_ops IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	_, err = f.store.ApproveStep(ctx, p.ID, p.Steps[0].ID, p.PlanHash, 7, cp.ViaUI)
	if !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("step accepted while locked: %v", err)
	}
	f.assertIdle(t, 1)
}

func TestFinalPreflight(t *testing.T) {
	for _, name := range []string{"queue", "claim", "hours", "keys", "revoke", "legacy"} {
		t.Run(name, func(t *testing.T) {
			f := review(t)
			l := f.propose(t)
			if name != "legacy" {
				f.injectDrift(t, name)
			}
			f.approve(t, l)
			now := time.Now()
			ctx := context.Background()
			if err := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now).Tick(ctx); err != nil {
				t.Fatal(err)
			}
			p, err := f.store.Get(ctx, l.PlanID)
			if err != nil || len(p.Steps) != 1 {
				t.Fatalf("lost step: %+v %v", p, err)
			}
			var applied, recorded, attempted bool
			err = f.Pool.QueryRow(ctx, `SELECT to_regclass('public.pilot_ops_region') IS NOT NULL,
 EXISTS(SELECT FROM sage.action_log),EXISTS(SELECT FROM sage.execution_attempt)`).
				Scan(&applied, &recorded, &attempted)
			want := name == "legacy"
			if err != nil || applied != want || recorded != want || attempted != want ||
				(!want && p.Steps[0].Runtime.State != cp.StateFailed) ||
				(want && p.Steps[0].Runtime.State != cp.StateExecuted) {
				t.Fatalf("late drift effect=%t, ledger=%t, attempt=%t, step=%+v %v",
					applied, recorded, attempted, p.Steps[0].Runtime, err)
			}
		})
	}
}

func (f *fixture) injectDrift(t *testing.T, name string) {
	t.Helper()
	f.exec(t, `CREATE TABLE public.test_control(label text);
 CREATE FUNCTION public.test_drift() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 IF NEW.state='running' AND OLD.state='queued' THEN
 CASE (SELECT label FROM public.test_control)
 WHEN 'queue' THEN UPDATE sage.action_queue SET precondition_hash=repeat('c',64);
 WHEN 'claim' THEN UPDATE sage.plan_step SET claimed_until=now();
 WHEN 'hours' THEN UPDATE sage.query_rollup_hourly SET epoch_break=true;
 WHEN 'keys' THEN ALTER TABLE pilot_ops ALTER region TYPE varchar(47);
 WHEN 'revoke' THEN UPDATE sage.plan_approval SET voided_at=now(),void_reason='stop';
 END CASE;
 END IF; RETURN NEW; END $$;
 CREATE TRIGGER test_drift AFTER UPDATE ON sage.plan_step
 FOR EACH ROW EXECUTE FUNCTION public.test_drift()`)
	_, err := f.Pool.Exec(context.Background(), "INSERT INTO public.test_control VALUES ($1)", name)
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) assertBinding(t *testing.T, p cp.Plan, r recommendation.Recommendation,
	l *bridge.Link) {
	t.Helper()
	ctx := context.Background()
	rt := p.Steps[0].Runtime
	var bound bool
	err := f.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sage.action_queue q
 JOIN sage.plan_step st ON st.queue_id=q.id AND st.finding_id=q.finding_id
 WHERE q.id=$1 AND q.action_log_id=st.action_log_id AND q.status='executed'
 AND q.recommendation_id=$2 AND q.content_hash=$3 AND q.recommendation_revision=$4
 AND q.precondition_hash=$5 AND q.expires_at=$6 AND decided_by=7
 AND q.proposed_by=$7 AND to_regclass('public.pilot_ops_region') IS NOT NULL)`,
		*rt.QueueID, r.ID, r.ContentHash, r.Revision, f.revision, l.ExpiresAt, p.OriginRef).Scan(&bound)
	if err != nil || !bound {
		t.Fatalf("queue binding: %t %v", bound, err)
	}
}

func TestRejectQueueSubstitutionBeforeRecommendationApproval(t *testing.T) {
	f := review(t)
	rec := f.recommendation(t, "optimizer")
	l := f.propose(t)
	f.exec(t, `CREATE FUNCTION public.change_pending() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN NEW.precondition_hash=repeat('d',64); RETURN NEW; END $$;
 CREATE TRIGGER change_pending BEFORE INSERT ON sage.action_queue
 FOR EACH ROW EXECUTE FUNCTION public.change_pending()`)
	f.approve(t, l)
	now := time.Now()
	ctx := context.Background()
	if err := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var refused bool
	err := f.Pool.QueryRow(ctx, `SELECT (SELECT state='proposed' FROM sage.recommendation WHERE id=$1)
 AND (SELECT status='failed' AND decided_at IS NULL FROM sage.action_queue)
 AND (SELECT state='failed' FROM sage.plan_step)
 AND NOT EXISTS(SELECT FROM sage.execution_attempt)
 AND to_regclass('public.pilot_ops_region') IS NULL`, rec.ID).Scan(&refused)
	if err != nil || !refused {
		t.Fatalf("stale queue was approved: %v %v", refused, err)
	}
}

func TestChangedAttributionRefused(t *testing.T) {
	f := review(t)
	l := f.propose(t)
	f.exec(t, "UPDATE sage.plan_step_origin SET prediction='{}', evidence_ids='{}'")
	_, err := f.store.Approve(context.Background(), l.PlanID, l.PlanHash, 7)
	if !errors.Is(err, cp.ErrNotApprovable) {
		t.Fatalf("changed attribution: %v", err)
	}
	f.assertIdle(t, 1)
}
