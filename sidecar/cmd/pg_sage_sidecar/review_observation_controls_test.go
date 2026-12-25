package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/trigger"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

type scheduledSession struct {
	router http.Handler
	rt     *databaseRuntime
	user   int
}

func scheduledAdmin(t *testing.T, rt *databaseRuntime) scheduledSession {
	t.Helper()
	mgr := fleet.NewManager(rt.cfg)
	p := rt.spec.Pool
	mgr.RegisterInstance(&fleet.DatabaseInstance{
		Name: rt.spec.Name, Pool: p, Status: &fleet.InstanceStatus{},
		ReviewPilotEnabled: rt.reviewPilotEnabled(),
	})
	deps := &api.RuntimeDeps{ConfigController: config.NewConfigController(rt.cfg, nil)}
	router, err := api.NewRouterFullRuntime(mgr, rt.cfg, p, nil, nil, rt.llmManager,
		deps, api.SessionAuthMiddleware(p))
	if err != nil {
		t.Fatal(err)
	}
	return scheduledSession{router: router, rt: rt, user: overrideAuthor(t, p)}
}

func (a scheduledSession) request(t *testing.T, id int64,
	action string) *httptest.ResponseRecorder {
	t.Helper()
	db := url.PathEscape(a.rt.spec.Name)
	path := fmt.Sprintf("/api/v1/databases/%s/review/runs/%d", db, id)
	method := http.MethodGet
	if action != "" {
		path += "/" + action
		method = http.MethodPost
	}
	return adminAPIRequest(t, a.router, a.rt.spec.Pool, a.user, method, path, struct{}{})
}

func (a scheduledSession) control(t *testing.T, id int64, action string, want int) {
	t.Helper()
	w := a.request(t, id, action)
	if w.Code != want {
		t.Fatalf("%s review %d: want HTTP %d, got %d", action, id, want, w.Code)
	}
	if want == http.StatusOK {
		var reply struct {
			ID       int64  `json:"run_id"`
			Accepted string `json:"accepted"`
		}
		if json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.ID != id ||
			reply.Accepted != action {
			t.Fatalf("wrong acknowledgement of %s for run %d: %+v", action, id, reply)
		}
	}
}

func (a scheduledSession) read(t *testing.T, id int64, state string) *coordinator.View {
	t.Helper()
	w := a.request(t, id, "")
	var v struct {
		coordinator.View
		Why []trigger.Trigger `json:"why_now"`
	}
	err := json.Unmarshal(w.Body.Bytes(), &v)
	if w.Code != http.StatusOK || err != nil || v.RunID != id || v.State != state ||
		len(v.Why) != 1 || v.Why[0].Kind != trigger.KindPreUpgrade ||
		v.Why[0].Detail["target_major"] != float64(18) {
		t.Fatalf("GET review %d expected %s and trigger, got HTTP %d %s, triggers=%d err=%v",
			id, state, w.Code, v.State, len(v.Why), err)
	}
	return &v.View
}

// A non-login role holds the same identity across observation and resume.
// Keep the administrative pool separate for granting and revoking access.
func installReviewRole(t *testing.T, rt *databaseRuntime) string {
	t.Helper()
	admin := rt.spec.Pool
	role := "sage_limited_" + randomSuffix(t)
	q := pgx.Identifier{role}.Sanitize()
	if _, err := admin.Exec(rt.ctx, "CREATE ROLE "+q+" NOLOGIN NOSUPERUSER"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP OWNED BY "+q+"; DROP ROLE "+q); err != nil {
			t.Errorf("remove disposable review role: %v", err)
		}
	})
	_, err := admin.Exec(rt.ctx, "GRANT USAGE ON SCHEMA sage TO "+q+
		"; GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA sage TO "+q+
		"; GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA sage TO "+q)
	if err != nil {
		t.Fatal(err)
	}
	cfg := admin.Config()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+q)
		return err
	}
	p, err := pgxpool.NewWithConfig(rt.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	rt.spec.Pool = p
	return q
}

func revokeHourlyRead(t *testing.T, rt *databaseRuntime, admin *pgxpool.Pool, q string) {
	t.Helper()
	if _, err := admin.Exec(rt.ctx, "REVOKE SELECT ON sage.query_rollup_hourly FROM "+q); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	_, err := rt.spec.Pool.Exec(rt.ctx, "SELECT queryid FROM sage.query_rollup_hourly LIMIT 1")
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("expected actual insufficient_privilege on hourly history, got %v", err)
	}
}

func TestScheduledReviewMissingTelemetryGrant(t *testing.T) {
	rt := boundaryRuntime(t, "no_hourly")
	steadyHours(t, rt)
	admin := rt.spec.Pool
	role := installReviewRole(t, rt)
	revokeHourlyRead(t, rt, admin, role)
	hits := attachReviewProvider(t, rt)
	v := scheduleBoundary(t, rt, 18)
	requireReviewFailure(t, v, "failure", "permission_denied", false)
	requireReviewFailure(t, v, "discovery", "permission_denied", false)
	requireStageSkips(t, v, "upstream_failure", v.Reason, "pack", "autovacuum",
		"capacity", "config", "connections", "indexes", "planstability", "schemadebt",
		"candidates", "index_retirement", "vacuum_debt", "model", "decision",
		"experiment", "proposal")
	if v.State != "failed" || v.Discovery.Source != "" || v.Pack != "" ||
		v.Usage.Runs != 0 || hits.Load() != 0 || v.Plan != nil || v.Observation != nil {
		t.Fatalf("read denial treated as missing observations or usable evidence: %s", v.State)
	}
}

// The database, reviewer OID and policy stay fixed. Only the ACL changes.
// Concurrent leader fencing is covered by TestOperatorPauseFencesLiveReadsAndSettlement.
func TestScheduledReviewRevokedTelemetryGrant(t *testing.T) {
	for _, wake := range []string{"scheduled", "operator"} {
		t.Run(wake, func(t *testing.T) {
			rt := boundaryRuntime(t, "revoke_"+wake)
			admin := rt.spec.Pool
			role := installReviewRole(t, rt)
			hits := attachReviewProvider(t, rt)
			v := scheduleBoundary(t, rt, 18)
			a := scheduledAdmin(t, rt)
			a.read(t, v.RunID, "waiting_observation")
			if v.Pack == "" || v.Observation == nil || v.Observation.Collection == nil ||
				v.Observation.Collection.State != "collecting" || v.RemainingCalls < 1 ||
				v.Usage.Runs != 1 || hits.Load() != 2 {
				t.Fatalf("missing successful first pass: state=%s hits=%d", v.State, hits.Load())
			}
			requireReviewStage(t, v, "discovery", "partial")
			if wake == "operator" {
				a.control(t, v.RunID, "pause", http.StatusOK)
				a.read(t, v.RunID, "waiting_operator")
			}
			steadyHours(t, rt)
			revokeHourlyRead(t, rt, admin, role)
			failed := checkRevokedWake(t, a, v, wake)
			_, err := admin.Exec(rt.ctx, "GRANT SELECT ON sage.query_rollup_hourly TO "+role)
			if err != nil {
				t.Fatal(err)
			}
			a.control(t, v.RunID, "resume", http.StatusConflict)
			if err := rt.deepCoordinator().Resume(rt.ctx); err != nil {
				t.Fatal(err)
			}
			still := a.read(t, v.RunID, "failed")
			if still.Revision != failed.Revision || still.RemainingCalls != failed.RemainingCalls ||
				still.Plan != nil || still.Usage.Runs != 1 || hits.Load() != 2 {
				t.Fatal("regrant revived a terminal review or repeated the model pass")
			}
			noReviewEffect(t, rt)
		})
	}
}

func checkRevokedWake(t *testing.T, a scheduledSession, v *coordinator.View,
	wake string) *coordinator.View {
	t.Helper()
	rt := a.rt
	if wake == "operator" {
		a.control(t, v.RunID, "resume", http.StatusOK)
		a.read(t, v.RunID, "queued")
	} else {
		// Make the normal observation due without waiting an hour.
		tag, err := rt.spec.Pool.Exec(rt.ctx, `UPDATE sage.review_investigation SET next_wake=now()
 WHERE run_id=$1 AND state='waiting_observation'`, v.RunID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("make observation due: %v, %v", tag, err)
		}
	}
	next := rt.deepCoordinator()
	next.Owner = "successor-" + randomSuffix(t)
	err := next.Resume(rt.ctx)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("expected fresh read denial at resume: %v", err)
	}
	got := a.read(t, v.RunID, "failed")
	requireReviewFailure(t, got, "failure", "permission_denied", false)
	requireReviewFailure(t, got, "discovery", "permission_denied", false)
	requireStageSkips(t, got, "upstream_failure", got.Reason, "proposal")
	for _, name := range []string{"pack", "model", "decision"} {
		before := requireReviewStage(t, v, name, "done")
		after := requireReviewStage(t, got, name, "done")
		if before.Ref == "" || after.Ref != before.Ref || after.Attempt != before.Attempt {
			t.Fatalf("failed wake replaced the prior %s receipt", name)
		}
	}
	o := got.Observation
	if got.Revision <= v.Revision || got.NextWake != nil || got.Pack != v.Pack ||
		got.RemainingCalls != v.RemainingCalls-1 || got.RemainingTokens != v.RemainingTokens ||
		got.Plan != nil || got.Discovery.QueryID != "" || got.Usage.Runs != 1 ||
		o == nil || o.State != "failed" || o.LastError == "" || o.Evidence.QueryID != "" ||
		o.Collection == nil || o.Collection.ID != v.Observation.Collection.ID ||
		o.Collection.State != "cancelled" || o.Collection.ObservedHours != 0 {
		t.Fatal("grant loss left live work, changed evidence or recharged the review")
	}
	noReviewEffect(t, rt)
	return got
}

// A replacement leader must leave an explicit operator wait alone. Resume
// must check current evidence even when the original provider budget is spent.
func TestScheduledReviewPauseResumeAcrossLeaderChange(t *testing.T) {
	rt := boundaryRuntime(t, "operator_wait")
	hits := attachReviewProvider(t, rt)
	v := scheduleBoundary(t, rt, 18)
	if v.State != "waiting_observation" || v.Observation == nil || v.RemainingTokens != 0 ||
		hits.Load() != 2 {
		t.Fatalf("cold-start state %s requests=%d", v.State, hits.Load())
	}
	a := scheduledAdmin(t, rt)
	a.control(t, v.RunID, "pause", http.StatusOK)
	paused := a.read(t, v.RunID, "waiting_operator")
	a.control(t, v.RunID, "pause", http.StatusConflict)
	steadyHours(t, rt)
	replacement := rt.deepCoordinator()
	replacement.Owner = "successor-" + randomSuffix(t)
	if err := replacement.Resume(rt.ctx); err != nil {
		t.Fatal(err)
	}
	still := a.read(t, v.RunID, "waiting_operator")
	if still.Revision != paused.Revision || still.RemainingCalls != v.RemainingCalls ||
		still.RemainingTokens != 0 || still.NextWake != nil || hits.Load() != 2 {
		t.Fatal("replacement leader reclaimed a paused review or changed its budget")
	}
	a.control(t, v.RunID, "resume", http.StatusOK)
	a.read(t, v.RunID, "queued")
	if err := replacement.Resume(rt.ctx); err != nil {
		t.Fatal(err)
	}
	got := a.read(t, v.RunID, "concluded")
	if got.Revision <= paused.Revision || got.RemainingCalls >= v.RemainingCalls ||
		got.RemainingTokens != 0 || got.Discovery.Calls != 40 || got.Discovery.Ratio != 1 ||
		got.Usage.Runs != 1 || got.Plan != nil || hits.Load() != 2 {
		t.Fatal("resume lost previous receipts, skipped fresh observation or replayed the model")
	}
	a.control(t, v.RunID, "resume", http.StatusConflict)
	noReviewEffect(t, rt)
}

func TestScheduledReviewCancelledWaitStaysClosed(t *testing.T) {
	rt := boundaryRuntime(t, "cancel_wait")
	hits := attachReviewProvider(t, rt)
	v := scheduleBoundary(t, rt, 18)
	a := scheduledAdmin(t, rt)
	a.read(t, v.RunID, "waiting_observation")
	a.control(t, v.RunID, "pause", http.StatusOK)
	a.control(t, v.RunID, "cancel", http.StatusOK)
	cancelled := a.read(t, v.RunID, "cancelled")
	a.control(t, v.RunID, "resume", http.StatusConflict)
	steadyHours(t, rt)
	if err := rt.deepCoordinator().Resume(rt.ctx); err != nil {
		t.Fatal(err)
	}
	got := a.read(t, v.RunID, "cancelled")
	if got.Revision != cancelled.Revision || got.NextWake != nil || got.Plan != nil ||
		got.RemainingCalls != v.RemainingCalls || got.Usage.Runs != 1 || hits.Load() != 2 ||
		got.Observation == nil || got.Observation.State != "cancelled" {
		t.Fatal("cancelled review changed after a fresh observation or lost its cancellation")
	}
	noReviewEffect(t, rt)
}

func scheduledProposal(t *testing.T, rt *databaseRuntime) *coordinator.View {
	t.Helper()
	hits := attachReviewProvider(t, rt)
	pilotfixture.Seed(t, rt.spec.Pool)
	v := scheduleBoundary(t, rt, 18)
	requireReviewStage(t, v, "proposal", "done")
	if hits.Load() != 2 || v.State != "concluded" || v.Plan == nil ||
		v.Plan.PlanID <= 0 || v.Plan.Status != "proposed" || v.Plan.ActionID != nil ||
		v.Plan.QueueID != nil || v.Discovery.Pilot == nil || v.Discovery.Pilot.Proposal == nil ||
		v.Plan.Revision != v.Discovery.Pilot.Revision || v.Plan.PlanHash == v.Plan.Revision {
		t.Fatalf("missing unapproved scheduled proposal for run %d", v.RunID)
	}
	return v
}

func TestScheduledReviewRejectedPlan(t *testing.T) {
	rt := boundaryRuntime(t, "rejected")
	v := scheduledProposal(t, rt)
	a := scheduledAdmin(t, rt)
	p := rt.spec.Pool
	base := fmt.Sprintf("/api/v1/plans/%d/", v.Plan.PlanID)
	db := "?database=" + url.QueryEscape(rt.spec.Name)
	w := adminAPIRequest(t, a.router, p, a.user, http.MethodPost, base+"reject"+db,
		map[string]string{"reason": "planned index overlaps an upcoming migration"})
	var reply struct {
		Status string `json:"status"`
		ID     int64  `json:"plan_id"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil ||
		reply.ID != v.Plan.PlanID || reply.Status != "rejected" {
		t.Fatalf("reject HTTP %d for plan %d: %+v", w.Code, v.Plan.PlanID, reply)
	}
	w = adminAPIRequest(t, a.router, p, a.user, http.MethodPost, base+"approve"+db,
		map[string]string{"plan_hash": v.Plan.PlanHash, "mode": "all"})
	if w.Code != http.StatusConflict {
		t.Fatalf("approval after rejection returned HTTP %d", w.Code)
	}
	if err := rt.deepCoordinator().Resume(rt.ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := pilotfixture.Engine(t, p, rt.cfg, rt.spec.Name, &now).Tick(rt.ctx); err != nil {
		t.Fatal(err)
	}
	got := a.read(t, v.RunID, "concluded")
	if got.Plan == nil || got.Plan.PlanID != v.Plan.PlanID || got.Plan.Status != "rejected" ||
		got.Plan.PlanHash != v.Plan.PlanHash || got.Plan.QueueID != nil || got.Plan.ActionID != nil {
		t.Fatal("rejection did not survive read and execution worker restart")
	}
	noReviewEffect(t, rt)
}
