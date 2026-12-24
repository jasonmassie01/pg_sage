package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

const revisionRejectBody = `{"reason":"different rollout window"}`

func postRevision(op http.Handler, url, body string, values ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, v := range values {
		req.Header.Add("X-Pg-Sage-Reviewed-Plan", v)
	}
	rec := httptest.NewRecorder()
	op.ServeHTTP(rec, req)
	return rec
}

func expectRevision(t *testing.T, r *httptest.ResponseRecorder, status int, value string) {
	t.Helper()
	var body struct{ Code, Status string }
	if err := json.Unmarshal(r.Body.Bytes(), &body); err != nil {
		t.Fatalf("decision is not JSON: %v", err)
	}
	got := body.Code
	if status == http.StatusOK {
		got = body.Status
	}
	if r.Code != status || got != value {
		t.Fatalf("got %d %s, want %d %s", r.Code, r.Body, status, value)
	}
}

func TestPlanRevisionMalformed(t *testing.T) {
	const date = "2026-10-01T18:39:01Z"
	const valid = goldenHash + "@" + date
	const prefix = goldenHash + "@"
	bad := [][]string{
		{""}, {valid, valid}, {valid + "," + valid}, {" " + valid}, {valid + " "},
		{strings.ToUpper(valid)}, {valid[1:]}, {"g" + valid[1:]}, {goldenHash},
		{strings.Repeat("0", 64) + "@" + date}, {prefix + "0001-01-01T00:00:00Z"},
		{prefix + "0000-07-07T01:02:03Z"}, {prefix + "2026-02-29T00:00:00Z"},
		{prefix + "2026-10-01T8:39:01Z"}, {prefix + "2026-10-01T18:39:01+24:00"},
		{prefix + "2026-10-01T18:39:01-01:60"}, {prefix + "2026-10-01T18:39:01,9Z"},
		{prefix + "2026-10-01T18:39:01.1234567890Z"}, {prefix + date + "@extra"},
	}
	for action, body := range map[string]string{
		"reject": revisionRejectBody, "cancel": "", "resume": `{"plan_hash":"` + goldenHash + `"}`,
	} {
		t.Run(action, func(t *testing.T) {
			f := newPlanFixture(t, "orders")
			op := f.router(testOperatorUser(), false)
			for i, values := range bad {
				t.Logf("case %d", i)
				r := postRevision(op, "/api/v1/plans/7/"+action, body, values...)
				expectRevision(t, r, 400, "invalid_request")
			}
			if len(f.fake.decisions) != 0 {
				t.Fatalf("invalid inputs reached the store: %v", f.fake.decisions)
			}
		})
	}
}

func revisionPlan(t *testing.T, pool *pgxpool.Pool) (http.Handler, string, changeplan.Plan) {
	t.Helper()
	p := twoStepPlan(t, pool, "revise before another operator acts")
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: pool,
		Status: &fleet.InstanceStatus{}})
	return planRouter(t, mgr, testOperatorUser()), fmt.Sprintf("/api/v1/plans/%d", p.ID), p
}

func readRevision(t *testing.T, op http.Handler, base string) string {
	t.Helper()
	code, out, body := planCall(t, op, http.MethodGet, base, "", "")
	if code != 200 {
		t.Fatalf("read plan: %d %s", code, body)
	}
	return out["plan_hash"].(string) + "@" + out["plan"].(map[string]any)["updated_at"].(string)
}

type revisionState struct {
	detail changeplan.Detail
	events []changeplan.Event
}

func snapshotRevision(t *testing.T, s *changeplan.Store, id int64) revisionState {
	t.Helper()
	detail, err := s.Detail(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return revisionState{detail, events}
}

func TestPlanRevisionEditedProposal(t *testing.T) {
	pool := planDB(t, "review_reject")
	op, base, p := revisionPlan(t, pool)
	s := changeplan.NewStore(pool)
	old := readRevision(t, op, base)
	edited, err := s.SetEdges(t.Context(), p.ID, nil, yesResolver{})
	if err != nil || edited.Status != changeplan.StatusProposed || p.PlanHash == edited.PlanHash {
		t.Fatalf("edit: %s %s %v", edited.Status, edited.PlanHash, err)
	}
	if a, err := s.ApproveStep(t.Context(), p.ID, edited.Steps[1].ID, edited.PlanHash, 63,
		changeplan.ViaCLI); err != nil || a.ID <= 0 {
		t.Fatalf("step approval: %d %v", a.ID, err)
	}
	fresh := readRevision(t, op, base)
	before := snapshotRevision(t, s, p.ID)
	for _, stale := range []string{old, p.PlanHash + fresh[64:], edited.PlanHash + old[64:]} {
		r := postRevision(op, base+"/reject", revisionRejectBody, stale)
		expectRevision(t, r, 409, "content_changed")
	}
	if !reflect.DeepEqual(before, snapshotRevision(t, s, p.ID)) {
		t.Fatal("stale rejection changed proposal, dependencies, approvals or events")
	}
	expectRevision(t, postRevision(op, base+"/reject", revisionRejectBody, fresh), 200, "rejected")
	after := snapshotRevision(t, s, p.ID)
	if len(after.events) != len(before.events)+1 || after.detail.Plan.Status != "rejected" ||
		len(after.detail.StepApprovals) != 1 || after.detail.StepApprovals[0].VoidedAt == nil ||
		after.events[len(before.events)].Detail["reason"] != "different rollout window" {
		t.Fatal("fresh rejection did not record exactly the requested change")
	}
}

func TestPlanRevisionApprovedAndEdited(t *testing.T) {
	pool := planDB(t, "review_cancel")
	op, base, p := revisionPlan(t, pool)
	s := changeplan.NewStore(pool)
	proposed := readRevision(t, op, base)
	if a, err := s.Approve(t.Context(), p.ID, p.PlanHash, 4); err != nil || a.ID <= 0 {
		t.Fatalf("approve: %d %v", a.ID, err)
	}
	approved := readRevision(t, op, base)
	before := snapshotRevision(t, s, p.ID)
	expectRevision(t, postRevision(op, base+"/cancel", "", proposed), 409, "content_changed")
	if !reflect.DeepEqual(before, snapshotRevision(t, s, p.ID)) {
		t.Fatal("stale cancellation changed the approved plan or its audit trail")
	}
	edited, err := s.SetEdges(t.Context(), p.ID, nil, yesResolver{})
	if err != nil || edited.Status != changeplan.StatusProposed || p.PlanHash == edited.PlanHash {
		t.Fatalf("edit: %s %s %v", edited.Status, edited.PlanHash, err)
	}
	expectRevision(t, postRevision(op, base+"/cancel", "", approved), 409, "content_changed")
	if a, err := s.Approve(t.Context(), p.ID, edited.PlanHash, 4); err != nil || a.ID <= 0 {
		t.Fatalf("re-approve: %d %v", a.ID, err)
	}
	expectRevision(t, postRevision(op, base+"/cancel", "", approved), 409, "content_changed")
	fresh := readRevision(t, op, base)
	at, err := time.Parse(time.RFC3339Nano, fresh[65:])
	if err != nil {
		t.Fatal(err)
	}
	shifted := at.In(time.FixedZone("half", -12600)).Format(time.RFC3339Nano)
	expectRevision(t, postRevision(op, base+"/cancel", "", fresh[:65]+shifted), 200, "cancelled")
	if got := planStatus(t, pool, p.ID); got != "cancelled" {
		t.Fatalf("fresh cancellation left %s", got)
	}
}

func TestPlanRevisionResumeAndLegacy(t *testing.T) {
	pool := planDB(t, "review_legacy")
	op, base, p := revisionPlan(t, pool)
	body := `{"plan_hash":"` + p.PlanHash + `"}`
	fresh := readRevision(t, op, base)
	stale := fresh[:65] + "2025-01-01T00:00:00.123456789Z"
	expectRevision(t, postRevision(op, base+"/resume", body, stale), 409, "content_changed")
	expectRevision(t, postRevision(op, base+"/resume", body, fresh), 409, "not_halted")
	expectRevision(t, postRevision(op, base+"/resume", body), 409, "not_halted")
	expectRevision(t, postRevision(op, base+"/reject", revisionRejectBody), 200, "rejected")
	op, base, p = revisionPlan(t, pool)
	s := changeplan.NewStore(pool)
	if a, err := s.Approve(t.Context(), p.ID, p.PlanHash, 8); err != nil || a.ID <= 0 {
		t.Fatalf("approve: %d %v", a.ID, err)
	}
	expectRevision(t, postRevision(op, base+"/cancel", ""), 200, "cancelled")
}

// Hold a writer open while the other request decides. A preflight read
// outside the lock would still see exactly what the operator reviewed.
func TestPlanRevisionRereadAfterLock(t *testing.T) {
	pool := planDB(t, "review_lock")
	op, base, p := revisionPlan(t, pool)
	fresh := readRevision(t, op, base)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `UPDATE sage.plan SET updated_at = updated_at + interval '1 second'
		WHERE id = $1`, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- postRevision(op, base+"/reject", revisionRejectBody, fresh) }()
	for limit := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var blocked bool
		// pg_stat_activity can cache a snapshot before the new session
		// connects. Look for a lock waiting on this exact transaction.
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&blocked)
		if err != nil || time.Now().After(limit) {
			t.Fatalf("decision did not block on concurrent writer: %v", err)
		}
		if blocked {
			break
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	expectRevision(t, <-done, 409, "content_changed")
	if got := planStatus(t, pool, p.ID); got != "proposed" {
		t.Fatalf("stale rejection after concurrent write left %s", got)
	}
}

func TestPlanRevisionExistingPreconditions(t *testing.T) {
	pool := planDB(t, "review_body")
	op, base, p := revisionPlan(t, pool)
	revision := readRevision(t, op, base)
	before := snapshotRevision(t, changeplan.NewStore(pool), p.ID)
	for _, c := range []struct{ action, body, want string }{
		{"reject", `{"reason":"  "}`, changeplan.CodeReasonRequired},
		{"cancel", `{"reason":5}`, "invalid_request"},
		{"resume", `{}`, changeplan.CodeHashRequired},
	} {
		r := postRevision(op, base+"/"+c.action, c.body, revision)
		expectRevision(t, r, 400, c.want)
	}
	missing := fmt.Sprintf("/api/v1/plans/%d/reject", p.ID+1)
	expectRevision(t, postRevision(op, missing, revisionRejectBody, revision), 404, "not_found")
	if !reflect.DeepEqual(before, snapshotRevision(t, changeplan.NewStore(pool), p.ID)) {
		t.Fatal("invalid input changed the plan")
	}
}

func TestPlanRevisionIndependentGrant(t *testing.T) {
	pool := planDB(t, "review_grant")
	op, base, p := revisionPlan(t, pool)
	s := changeplan.NewStore(pool)
	ctx := t.Context()
	grant := func(idx int) int64 {
		t.Helper()
		a, err := s.ApproveStep(ctx, p.ID, p.Steps[idx].ID, p.PlanHash, 6, changeplan.ViaCLI)
		if err != nil || a.ID <= 0 {
			t.Fatalf("grant stage %d: %v", idx+1, err)
		}
		return a.ID
	}
	old := readRevision(t, op, base)
	first := grant(0)
	before := snapshotRevision(t, s, p.ID)
	r := postRevision(op, base+"/reject", revisionRejectBody, old)
	expectRevision(t, r, 409, "content_changed")
	if grant(0) != first || !reflect.DeepEqual(before, snapshotRevision(t, s, p.ID)) {
		t.Fatal("a stale reject or repeated grant changed the first approval or revision")
	}
	send := reviewedPlanRequest(t, op, base, p.PlanHash)
	send(409, "approvals_changed", "none")
	send(200, "approved", "1")
	approved := readRevision(t, op, base)
	second := grant(1)
	both := snapshotRevision(t, s, p.ID)
	expectRevision(t, postRevision(op, base+"/cancel", "", approved), 409, "content_changed")
	fresh := readRevision(t, op, base)
	if grant(1) != second || second == first || !reflect.DeepEqual(both,
		snapshotRevision(t, s, p.ID)) {
		t.Fatal("stale cancellation or repeated stage advanced the approved plan")
	}
	expectRevision(t, postRevision(op, base+"/cancel", "", fresh), 200, "cancelled")
}
