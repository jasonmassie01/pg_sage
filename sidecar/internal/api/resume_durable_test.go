package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/fleet"
)

func stopDirectly(t *testing.T, pool *pgxpool.Pool, actor string) {
	t.Helper()
	var ok bool
	err := pool.QueryRow(t.Context(), `SELECT sage.emergency_stop(true, $1)`, actor).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("SQL stop %q: %v, %v", actor, ok, err)
	}
}

func assertNoRelease(t *testing.T, pool *pgxpool.Pool, actor string) {
	t.Helper()
	if state, by := persistedStopActor(t, pool); state != "true" || by != actor {
		t.Fatalf("durable stop overwritten: state=%q actor=%q", state, by)
	}
	var changes int
	err := pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.config_audit
		WHERE key='emergency_stop' AND new_value='false'`).Scan(&changes)
	if err != nil || changes != 0 {
		t.Fatalf("unexpected release in audit: changes=%d err=%v", changes, err)
	}
}

func TestReviewedResumeMustNotOverrideANewerSQLStop(t *testing.T) {
	pool := stopTestDB(t)
	r, mgr := stopRouter(t, pool, testOperatorUser())
	latchForReview(t, mgr, "orders")
	before := reviewedBody(t, r, "orders")
	stopDirectly(t, pool, "new incident")
	w := sendReviewed(r, resumeOrders, before)
	if w.Code != 409 || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
		t.Fatalf("SQL stop lost before reconciliation: HTTP %d %s", w.Code, w.Body.String())
	}
	assertNoRelease(t, pool, "new incident")
	mgr.ReconcileStops(t.Context())
	if v := fleetStopView(t, r); !v.EmergencyStopped || v.EmergencyStoppedBy != "new incident" {
		t.Fatalf("new attribution was not published: %+v", v)
	}
	if w = sendReviewed(r, resumeOrders, before); w.Code != 409 {
		t.Fatalf("stale review after reconcile: HTTP %d %s", w.Code, w.Body.String())
	}
	assertNoRelease(t, pool, "new incident")
	if w = sendReviewed(r, resumeOrders, reviewedBody(t, r, "orders")); w.Code != 200 {
		t.Fatalf("new SQL review: HTTP %d %s", w.Code, w.Body.String())
	}
	if state, by := persistedStopActor(t, pool); state != "false" || by != "operator@test.com" {
		t.Fatalf("release after reconcile failed: state=%q actor=%q", state, by)
	}
}

func TestReviewedResumeRespectsTheDatabaseClockAndSameValueUpdates(t *testing.T) {
	pool := stopTestDB(t)
	stopDirectly(t, pool, "incident")
	dated := time.Date(2023, 7, 1, 11, 12, 13, 451000, time.UTC)
	setTime := func() {
		tag, err := pool.Exec(t.Context(), `UPDATE sage.config SET updated_at=$1
			WHERE key='emergency_stop'`, dated)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("restore stop clock: %s, %v", tag, err)
		}
	}
	setTime()
	r, mgr := stopRouter(t, pool, testOperatorUser())
	if view := fleetStopView(t, r); view.EmergencyStoppedAt == nil ||
		!view.EmergencyStoppedAt.Equal(dated) {
		t.Fatalf("restore lost database clock: %+v", view)
	}
	before := reviewedBody(t, r, "orders")
	mgr.ReconcileStops(t.Context())
	if reviewedBody(t, r, "orders") != before {
		t.Fatal("unchanged inventory refreshed the stop identity")
	}
	setTime()
	if w := sendReviewed(r, resumeOrders, before); w.Code != 409 {
		t.Fatalf("a later transaction reused the same timestamp: HTTP %d", w.Code)
	}
	mgr.ReconcileStops(t.Context())
	if w := sendReviewed(r, resumeOrders, before); w.Code != 409 {
		t.Fatalf("timestamp collision accepted after reconcile: HTTP %d", w.Code)
	}
	assertNoRelease(t, pool, "incident")
	now := reviewedBody(t, r, "orders")
	if now == before {
		t.Fatal("a new transaction must require a new review")
	}
	if w := sendReviewed(r, resumeOrders, now); w.Code != 200 {
		t.Fatalf("fresh release after clock collision: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestReviewedResumeRestoredStopSurvivesSidecarRestart(t *testing.T) {
	pool := stopTestDB(t)
	r, first := stopRouter(t, pool, testOperatorUser())
	latchForReview(t, first, "orders")
	before := reviewedBody(t, r, "orders")
	restarted, second := stopRouter(t, pool, testOperatorUser())
	if w := sendReviewed(restarted, resumeOrders, before); w.Code != 409 ||
		!second.InstanceStopped(second.GetInstance("orders")) {
		t.Fatalf("a restart accepted older browser state: HTTP %d", w.Code)
	}
	assertNoRelease(t, pool, "on-call")
	now := reviewedBody(t, restarted, "orders")
	w := sendReviewed(restarted, resumeOrders, now)
	if w.Code != 200 || second.InstanceStopped(second.GetInstance("orders")) {
		t.Fatalf("restored release: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestReviewedResumeStaleFleetRequestPreservesScope(t *testing.T) {
	pool := stopTestDB(t)
	r, mgr := stopRouter(t, pool, testOperatorUser())
	mgr.UseFleetStopStore(fleet.NewPGFleetStopStore(pool))
	latchForReview(t, mgr, "")
	before := reviewedBody(t, r, "all")
	stopDirectly(t, pool, "new SQL stop")
	w := sendReviewed(r, "/api/v1/resume", before)
	if w.Code != 409 || !mgr.FleetStopped() {
		t.Fatalf("fleet scope released by a stale review: HTTP %d %s", w.Code, w.Body.String())
	}
	assertNoRelease(t, pool, "new SQL stop")
	checkFleetFlags(t, pool, "fleet", "true")
	mgr.ReconcileStops(t.Context())
	now := reviewedBody(t, r, "all")
	if w := sendReviewed(r, "/api/v1/resume", now); w.Code != 200 || mgr.FleetStopped() {
		t.Fatalf("approved fleet release: HTTP %d %s", w.Code, w.Body.String())
	}
	checkFleetFlags(t, pool, "database", "false")
}

func checkFleetFlags(t *testing.T, pool *pgxpool.Pool, wantScope, wantFleet string) {
	t.Helper()
	for key, want := range map[string]string{
		fleet.FleetScopeKey: wantScope, fleet.FleetStopKey: wantFleet,
	} {
		var got string
		err := pool.QueryRow(t.Context(), `SELECT value FROM sage.config
			WHERE key=$1 AND COALESCE(database_id, 0)=0`, key).Scan(&got)
		if err != nil || got != want {
			t.Errorf("%s=%q, want %q, err=%v", key, got, want, err)
		}
	}
}

func TestReviewedResumeCannotReleaseWithoutItsAudit(t *testing.T) {
	pool := stopTestDB(t)
	r, mgr := stopRouter(t, pool, testOperatorUser())
	mgr.UseFleetStopStore(fleet.NewPGFleetStopStore(pool))
	latchForReview(t, mgr, "")
	_, err := pool.Exec(t.Context(), `ALTER TABLE sage.config_audit
		ADD CONSTRAINT test_reject_release CHECK (
			key <> 'emergency_stop' OR new_value <> 'false') NOT VALID`)
	if err != nil {
		t.Fatal(err)
	}
	before := reviewedBody(t, r, "all")
	w := sendReviewed(r, "/api/v1/resume", before)
	if w.Code != 500 || !mgr.FleetStopped() || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
		t.Fatalf("missing release audit: HTTP %d %s", w.Code, w.Body.String())
	}
	assertNoRelease(t, pool, "on-call")
	checkFleetFlags(t, pool, "fleet", "true")
}

// Observe real lock contention instead of guessing whether the HTTP request
// happened to reach the transaction before the other connection committed.
func waitForStopWriter(t *testing.T, pool *pgxpool.Pool, lockOwner uint32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		var waiting bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT FROM pg_stat_activity
			WHERE datname=current_database() AND $1::int=ANY(pg_blocking_pids(pid))
		)`, int(lockOwner)).Scan(&waiting)
		if err != nil {
			t.Fatalf("waiting for blocked resume: %v", err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReviewedResumeSeesSQLCommitAfterWaitingOnRowLock(t *testing.T) {
	pool := stopTestDB(t)
	r, mgr := stopRouter(t, pool, testOperatorUser())
	latchForReview(t, mgr, "orders")
	review := reviewedBody(t, r, "orders")
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		err := tx.Rollback(context.Background())
		if err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Error(err)
		}
	}()
	if _, err := tx.Exec(t.Context(), `SELECT sage.emergency_stop(true, 'late commit')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- sendReviewed(r, resumeOrders, review) }()
	waitForStopWriter(t, pool, tx.Conn().PgConn().PID())
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-done:
		if w.Code != http.StatusConflict || !mgr.InstanceStopped(mgr.GetInstance("orders")) {
			t.Fatalf("newly committed stop overwritten: HTTP %d %s", w.Code, w.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("release did not return after SQL commit")
	}
	assertNoRelease(t, pool, "late commit")
}

func TestReviewedResumePreflightsEveryMemberBeforeFirstWrite(t *testing.T) {
	orders, logs := stopTestDB(t), stopTestDB(t)
	r, mgr := stopRouter(t, orders, testOperatorUser())
	_, second := stopRouter(t, logs, testOperatorUser())
	inst := second.GetInstance("orders")
	inst.Name = "logs"
	mgr.RegisterInstance(inst)
	latchForReview(t, mgr, "")
	body := reviewedBody(t, r, "all")
	view := readResumeInventory(t, r)
	if len(view.Databases) != 2 {
		t.Fatalf("missing second member: %+v", view.Databases)
	}
	// Change the last target in the review. Independent per-row checks alone
	// would already have released the first member before reaching this one.
	first, last := orders, logs
	if view.Databases[1].Name == "orders" {
		first, last = logs, orders
	}
	stopDirectly(t, last, "newer")
	w := sendReviewed(r, "/api/v1/resume", body)
	if w.Code != 409 || !mgr.FleetStopped() {
		t.Fatalf("stale fleet review: HTTP %d %s", w.Code, w.Body.String())
	}
	assertNoRelease(t, first, "on-call")
	assertNoRelease(t, last, "newer")
	for _, member := range mgr.Instances() {
		if !mgr.InstanceStopped(member) {
			t.Errorf("released %s despite a stale roster", member.Name)
		}
	}
}
