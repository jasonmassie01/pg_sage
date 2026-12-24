package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

// Use the real pilot proof and decision store. A generic plan never records review authority.
func appApprovalPilot(t *testing.T, pool *pgxpool.Pool) *bridge.Link {
	t.Helper()
	ctx := t.Context()
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	seed.Operator(t, pool)
	seed.Regression(t, pool)
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "advisory"
	cfg.Review.DeepReview.Enabled = true
	cfg.Review.ModelPass = config.ReviewModelPassOff
	cfg.Safety.DDLTimeoutSeconds = 60
	cfg.Verify.WindowMinutes = 5
	c := coordinator.Coordinator{Pool: pool, Config: cfg, Database: "orders",
		Owner: "app-test", Platform: "postgres", Version: "17"}
	var run int64
	err := pool.QueryRow(ctx, `INSERT INTO sage.review_run
 (database_name,kind,rubric_version,status,finished_at)
 VALUES($1,'review','v1','done',now()) RETURNING id`, c.Database).Scan(&run)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx, rubric.Outcome{RunID: run}); err != nil {
		t.Fatal(err)
	}
	link, err := bridge.Propose(ctx, pool, c.Database, run, true)
	if err != nil || link == nil || link.Status != "proposed" || link.StepID < 1 {
		t.Fatalf("pending pilot with a stage: %+v, %v", link, err)
	}
	return link
}

func appApprovalRequest(t *testing.T, h http.Handler, email, path, body string, want int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path+"?database=orders", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer platform-token")
	req.Header.Set("X-Forwarded-Email", email)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("POST %s = %d, want %d: %s", path, w.Code, want, w.Body.String())
	}
}

// The two stores deliberately have unrelated accounts numbered 7. Each request must
// carry its own creation timestamp, including step approvals after a plan approval.
func TestAppModePlanApproveBindsReviewUser(t *testing.T) {
	target := planDB(t, "app_approval_target")
	link := appApprovalPilot(t, target)
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: target,
		ReviewPilotEnabled: true, Status: &fleet.InstanceStatus{}})
	mux := http.NewServeMux()
	registerPlanRoutes(mux, mgr, nil, true)
	base := fmt.Sprintf("/api/v1/plans/%d", link.PlanID)
	body := `{"plan_hash":"` + link.PlanHash + `","mode":"step"}`
	mock := func(context.Context, string, string) (*auth.User, error) {
		return &auth.User{ID: 7, Role: auth.RoleOperator}, nil
	}
	incomplete := databricksAppAuthMiddleware(mock)(mux)
	appApprovalRequest(t, incomplete, "op@example.test", base+"/approve", body, http.StatusConflict)
	if got := planStatus(t, target, link.PlanID); got != "proposed" {
		t.Fatalf("approval missing account timestamp changed status to %q", got)
	}
	meta := planDB(t, "app_approval_meta")
	cfg := auth.DatabricksAppConfig{Workspace: "https://workspace.cloud.databricks.com",
		AdminEmail: "owner@example.test"}
	created := time.Unix(1700000000, 123456000).UTC()
	_, err := meta.Exec(t.Context(), `INSERT INTO sage.users(id,email,role,created_at)
 VALUES(7,$1,'admin',$2)`, cfg.AdminEmail, created)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.BootstrapDatabricksAppAdmin(t.Context(), meta, cfg); err != nil {
		t.Fatal(err)
	}
	app := DatabricksAppAuthMiddleware(meta, cfg)(mux)
	appApprovalRequest(t, app, cfg.AdminEmail, base+"/approve", body, http.StatusOK)
	step := fmt.Sprintf("%s/steps/%d/approve", base, link.StepID)
	appApprovalRequest(t, app, cfg.AdminEmail, step,
		`{"plan_hash":"`+link.PlanHash+`"}`, http.StatusOK)
	assertAppApprovals(t, target, link, created)
}

func assertAppApprovals(t *testing.T, pool *pgxpool.Pool, link *bridge.Link, created time.Time) {
	t.Helper()
	var valid bool
	err := pool.QueryRow(t.Context(), `SELECT count(*)=2
 AND count(*) FILTER (WHERE step_id IS NULL)=1
 AND count(*) FILTER (WHERE step_id=$2)=1
 AND count(*) FILTER (WHERE detail->'review_authority'->>'kind'='user'
   AND detail->'review_authority'->>'owner'='7'
   AND (detail->'review_authority'->>'created_us')::bigint=$3)=2
 AND NOT EXISTS(SELECT FROM sage.action_queue)
 FROM sage.plan_event WHERE plan_id=$1 AND kind='approved'`,
		link.PlanID, link.StepID, created.UnixMicro()).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("expected both events to bind the App account with no queued work: %t %v", valid, err)
	}
}
