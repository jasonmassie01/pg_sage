package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcptoken"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

// Exercise the installed plan runner. A second database with a colliding
// local admin ID catches an accidental fallback to the monitored database.
type pilotOperator struct {
	rt              *databaseRuntime
	control, target *pgxpool.Pool
	link            *bridge.Link
	user            int
}

func newPilotOperator(t *testing.T, mode string) *pilotOperator {
	t.Helper()
	ctx := t.Context()
	rt := reviewRuntime(t, ctx, "live_operator", true)
	rt.cfg.Mode = mode
	rt.cfg.API.DatabaseGrants = true
	rt.cfg.Review.DeepReview.Enabled = true
	rt.cfg.Trust.Level = "advisory"
	rt.cfg.Safety.DDLTimeoutSeconds = 60
	rt.spec.Name = "logical_orders"
	f := &pilotOperator{rt: rt, target: rt.spec.Pool, control: rt.spec.Pool}
	if err := schema.MigrateConfigSchema(ctx, f.target); err != nil {
		t.Fatal(err)
	}
	if mode == "fleet" || mode == "meta" {
		f.control = clusterPool(t, ctx, "approval_control")
		if err := schema.MigrateConfigSchema(ctx, f.control); err != nil {
			t.Fatal(err)
		}
	}
	rt.spec.ControlPool = f.control
	f.user = overrideAuthor(t, f.control)
	f.exec(t, f.control, "UPDATE sage.users SET role='operator' WHERE id=$1", f.user)
	if f.control != f.target {
		f.exec(t, f.target, `INSERT INTO sage.users (id,email,password,role)
    VALUES($1,'local-admin@example.test','unusable-test-hash','admin')`, f.user)
	}
	f.exec(t, f.control, `INSERT INTO sage.user_database_grants(user_id,database_name,role)
   VALUES($1,$2,'operator')`, f.user, rt.spec.Name)
	f.link = f.propose(t)
	return f
}

func (f *pilotOperator) exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *pilotOperator) propose(t *testing.T) *bridge.Link {
	t.Helper()
	ctx := t.Context()
	c := coordinator.Coordinator{Pool: f.target, Database: f.rt.spec.Name, Config: f.rt.cfg,
		Owner: "leader", Platform: "postgres", Version: "17"}
	var run int64
	err := f.target.QueryRow(ctx, `INSERT INTO sage.review_run(database_name,kind,rubric_version,
   status,finished_at) VALUES($1,'review','v1','done',now()) RETURNING id`, c.Database).Scan(&run)
	if err != nil {
		t.Fatal(err)
	}
	seed.Regression(t, f.target)
	if err = c.Run(ctx, rubric.Outcome{RunID: run}); err != nil {
		t.Fatal(err)
	}
	f.rt.cfg.Review.DeepReview.ProposalsEnabled = true
	l, err := bridge.Propose(ctx, f.target, c.Database, run, true)
	if err != nil || l == nil || l.PlanID <= 0 || l.Status != "proposed" {
		t.Fatalf("expected pending pilot plan: %+v %v", l, err)
	}
	return l
}

func (f *pilotOperator) approve(t *testing.T, bearer bool) {
	t.Helper()
	mgr := fleet.NewManager(f.rt.cfg)
	db := f.rt.spec.Name
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: db, Pool: f.target,
		Status: &fleet.InstanceStatus{}, ReviewPilotEnabled: true})
	deps := &api.RuntimeDeps{ConfigController: config.NewConfigController(f.rt.cfg, nil)}
	router, err := api.NewRouterFullRuntime(mgr, f.rt.cfg, f.control, nil, nil, nil, deps,
		api.SessionAuthMiddleware(f.control))
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/plans/%d/approve?database=%s", f.link.PlanID, db)
	// Both transports use "api", so the channel alone cannot attest the credential.
	body := map[string]string{"plan_hash": f.link.PlanHash, "mode": "all", "via": "api"}
	var w *httptest.ResponseRecorder
	if !bearer {
		w = adminAPIRequest(t, router, f.control, f.user, http.MethodPost, path, body)
	} else {
		tok, err := mcptoken.NewStore(f.control).Create(t.Context(), mcptoken.CreateRequest{
			Kind: mcptoken.KindOperator, Name: "pilot operator", OwnerUserID: f.user, CreatedBy: "fixture",
			Scopes: []string{"read", "approve"}, Databases: []string{db}, ExpiresIn: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok.Secret)
		w = httptest.NewRecorder()
		router.ServeHTTP(w, req)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("approve via API: %d %s", w.Code, w.Body.String())
	}
}

func (f *pilotOperator) worker(t *testing.T) planTicker {
	t.Helper()
	rt := f.rt
	_, err := policy.NewStore(f.control).Bootstrap(t.Context(), policy.Scope{}, "unattended", "test")
	if err != nil {
		t.Fatal(err)
	}
	ex := executor.New(f.target, rt.cfg, time.Time{}, func(string, string, ...any) {})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := ex.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	doc := policy.UnattendedProfile()
	doc.MaintenanceWindows = []string{"always"}
	ex.EnableStandingPolicyDocument(doc, nil)
	rt.executor = ex
	worker := rt.buildPlanEngine()
	if worker == nil {
		t.Fatal("no installed plan engine")
	}
	return worker
}

func (f *pilotOperator) run(t *testing.T, wantApplied, wantQueue bool) {
	t.Helper()
	if err := f.worker(t).Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check(t, wantApplied, wantQueue)
}

func (f *pilotOperator) check(t *testing.T, wantApplied, wantQueue bool) {
	t.Helper()
	var applied, queued, recorded, attempted bool
	err := f.target.QueryRow(t.Context(), `SELECT to_regclass('public.pilot_ops_region') IS NOT NULL,
   EXISTS(SELECT FROM sage.action_queue),EXISTS(SELECT FROM sage.action_log),
   EXISTS(SELECT FROM sage.execution_attempt)`).Scan(&applied, &queued, &recorded, &attempted)
	if err != nil || applied != wantApplied || recorded != wantApplied || attempted != wantApplied ||
		queued != wantQueue {
		t.Fatalf("applied=%v queued=%v ledger=%v attempt=%v error=%v",
			applied, queued, recorded, attempted, err)
	}
	p, err := changeplan.NewStore(f.target).Get(t.Context(), f.link.PlanID)
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("read plan: %+v %v", p, err)
	}
	if !wantQueue && p.Status != changeplan.StatusVoided {
		t.Fatalf("authority refusal must terminate before dispatch: %+v", p)
	}
	if wantQueue && !wantApplied && p.Steps[0].Runtime.State != changeplan.StateFailed {
		t.Fatalf("late revocation left a runnable item: %+v", p)
	}
}

func TestPilotLiveSessionAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, mode, sql string
		applied         bool
	}{
		{"local_operator", "standalone", "UPDATE sage.user_database_grants SET role='viewer'", true},
		{"revoked", "standalone", "UPDATE sage.users SET role='viewer'", false},
		{"disabled", "standalone", "UPDATE sage.users SET disabled_at=now()", false},
		{"deleted", "standalone", "DELETE FROM sage.users", false},
		{"reused_id", "fleet",
			"UPDATE sage.users SET created_at=created_at + interval '1 microsecond'", false},
		{"operator_grant", "fleet", "UPDATE sage.user_database_grants SET role='operator'", true},
		{"viewer_grant", "fleet", "UPDATE sage.user_database_grants SET role='viewer'", false},
		{"different_alias", "meta", "UPDATE sage.user_database_grants SET database_name='other'", false},
		{"unscoped", "meta", "DELETE FROM sage.user_database_grants", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPilotOperator(t, tc.mode)
			f.approve(t, false)
			f.exec(t, f.control, tc.sql)
			f.run(t, tc.applied, tc.applied)
		})
	}
}

// A control database that cannot be read is an outage, not a refusal: the
// tick reports the cause, the plan stays approved and nothing starts. Once
// the control database answers, the same approval applies.
func TestPilotLiveAuthorityOutageWaits(t *testing.T) {
	f := newPilotOperator(t, "fleet")
	f.approve(t, false)
	f.exec(t, f.control, "ALTER TABLE sage.user_database_grants RENAME TO offline")
	w := f.worker(t)
	err := w.Tick(t.Context())
	if err == nil || !strings.Contains(err.Error(), "could not be read") ||
		!strings.Contains(err.Error(), `"sage.user_database_grants" does not exist`) {
		t.Fatalf("outage tick must report its cause: %v", err)
	}
	var started bool
	err = f.target.QueryRow(t.Context(), `SELECT to_regclass('public.pilot_ops_region') IS NOT NULL
   OR EXISTS(SELECT FROM sage.action_queue) OR EXISTS(SELECT FROM sage.action_log)
   OR EXISTS(SELECT FROM sage.execution_attempt)`).Scan(&started)
	if err != nil || started {
		t.Fatalf("an outage must start nothing: started=%v error=%v", started, err)
	}
	p, err := changeplan.NewStore(f.target).Get(t.Context(), f.link.PlanID)
	if err != nil || p.Status != changeplan.StatusApproved {
		t.Fatalf("an outage must keep the approval: %+v %v", p, err)
	}
	f.exec(t, f.control, "ALTER TABLE sage.offline RENAME TO user_database_grants")
	if err = w.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check(t, true, true)
}

func TestPilotLiveBearerAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		applied   bool
	}{
		{"owner_and_token", "SELECT 1", true},
		{"revoked", "UPDATE sage.mcp_tokens SET revoked_at=now(),revoked_by='test'", false},
		{"expired", `UPDATE sage.mcp_tokens SET created_at=now()-interval '2 hours',
      expires_at=now()-interval '1 hour'`, false},
		{"wrong_scope", "UPDATE sage.mcp_tokens SET scopes=ARRAY['read']", false},
		{"wrong_db", "UPDATE sage.mcp_tokens SET databases=ARRAY['other']", false},
		{"owner_downgrade", "UPDATE sage.users SET role='viewer'", false},
		{"grant_removed", "UPDATE sage.user_database_grants SET role='viewer'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPilotOperator(t, "fleet")
			f.approve(t, true)
			f.exec(t, f.control, tc.sql)
			f.run(t, tc.applied, tc.applied)
		})
	}
}

func TestPilotLiveAuthorityAfterApproval(t *testing.T) {
	for _, phase := range []string{"starting", "queued", "running"} {
		t.Run(phase, func(t *testing.T) {
			f := newPilotOperator(t, "standalone")
			f.approve(t, false)
			f.exec(t, f.target, `CREATE FUNCTION public.remove_operator() RETURNS trigger
       LANGUAGE plpgsql AS $$
       BEGIN
         IF NEW.state=TG_ARGV[0] THEN UPDATE sage.users SET role='viewer'; END IF;
         RETURN NEW;
       END $$`)
			// Simulate a concurrent account change at each real phase boundary.
			triggers := map[string]string{
				"starting": `CREATE TRIGGER revoke_op AFTER UPDATE ON sage.plan_step FOR EACH ROW
          EXECUTE FUNCTION public.remove_operator('starting')`,
				"queued": `CREATE TRIGGER revoke_op AFTER UPDATE ON sage.plan_step FOR EACH ROW
          EXECUTE FUNCTION public.remove_operator('queued')`,
				"running": `CREATE TRIGGER revoke_op AFTER UPDATE ON sage.plan_step FOR EACH ROW
          EXECUTE FUNCTION public.remove_operator('running')`,
			}
			f.exec(t, f.target, triggers[phase])
			f.run(t, false, phase != "starting")
		})
	}
}

func TestPilotLiveAuthorityRejectsMissingProvenance(t *testing.T) {
	f := newPilotOperator(t, "standalone")
	f.exec(t, f.target, `INSERT INTO sage.plan_approval(plan_id,plan_hash,approver_user_id,mode,via)
    VALUES ($1,$2,$3,'all','api')`, f.link.PlanID, f.link.PlanHash, f.user)
	f.exec(t, f.target, `UPDATE sage.plan SET status='approved' WHERE id=$1`, f.link.PlanID)
	f.run(t, false, false)
}

func TestPilotLiveAuthorityIncludesBothDecisions(t *testing.T) {
	for _, who := range []string{"plan", "step", "none"} {
		t.Run(who, func(t *testing.T) {
			f := newPilotOperator(t, "fleet")
			f.approve(t, false)
			stepUser := overrideAuthor(t, f.control)
			store := changeplan.NewStore(f.target).WithReviewPilot(true, f.rt.spec.Name)
			plan, err := store.Get(t.Context(), f.link.PlanID)
			if err != nil || len(plan.Steps) != 1 {
				t.Fatalf("pilot: %+v %v", plan, err)
			}
			var created time.Time
			err = f.control.QueryRow(t.Context(),
				"SELECT created_at FROM sage.users WHERE id=$1", stepUser).Scan(&created)
			if err != nil {
				t.Fatal(err)
			}
			ctx := changeplan.WithReviewUser(t.Context(), stepUser, created)
			sa, err := store.ApproveStep(ctx, plan.ID, plan.Steps[0].ID, plan.PlanHash,
				stepUser, changeplan.ViaUI)
			if err != nil || sa.ApproverUserID != stepUser {
				t.Fatalf("step approval: %+v %v", sa, err)
			}
			if who != "none" {
				user := f.user
				if who == "step" {
					user = stepUser
				}
				f.exec(t, f.control, "UPDATE sage.users SET disabled_at=now() WHERE id=$1", user)
			}
			f.run(t, who == "none", who == "none")
		})
	}
}

func TestPilotLiveAuthorityAfterRestart(t *testing.T) {
	f := newPilotOperator(t, "fleet")
	f.approve(t, true)
	f.exec(t, f.target, `CREATE FUNCTION public.refuse_queue() RETURNS trigger LANGUAGE plpgsql
   AS $$ BEGIN RAISE EXCEPTION 'interrupted'; END $$;
   CREATE TRIGGER refuse_approval BEFORE INSERT ON sage.action_queue
    FOR EACH ROW EXECUTE FUNCTION public.refuse_queue()`)
	if err := f.worker(t).Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	var starting bool
	err := f.target.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM sage.plan_step
  WHERE state='starting' AND queue_id IS NULL)`).Scan(&starting)
	if err != nil || !starting {
		t.Fatalf("missing interrupted step=%v error=%v", starting, err)
	}
	f.exec(t, f.target, `DROP TRIGGER refuse_approval ON sage.action_queue;
    UPDATE sage.plan_step SET claimed_until=now()-interval '1 second'`)
	f.exec(t, f.control, `UPDATE sage.mcp_tokens SET revoked_at=now(),revoked_by='test'`)
	f.run(t, false, false)
}

func TestPilotLiveGrantConfiguration(t *testing.T) {
	var absent *databaseRuntime
	if absent.reviewAuthority().Control != nil {
		t.Fatal("nil runtime granted a control pool")
	}
	f := newPilotOperator(t, "fleet")
	f.rt.cfg.API.DatabaseGrants = false
	f.approve(t, true)
	f.exec(t, f.control, `UPDATE sage.user_database_grants SET role='viewer'`)
	f.run(t, true, true)
	f.rt.spec.ControlPool = nil
	if f.rt.reviewAuthority().Control != nil {
		t.Fatal("missing fleet auth pool used local schema")
	}
	f.rt.cfg.Mode = "meta"
	f.rt.spec.ControlPool = f.target
	if f.rt.reviewAuthority().Control != nil {
		t.Fatal("missing meta auth pool used member schema")
	}
}
