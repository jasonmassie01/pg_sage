package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

type ordinaryApproval struct {
	e *Executor
	q *store.ActionStore
	c recommendation.Candidate
	f analyzer.Finding
}

func newOrdinaryApproval(t *testing.T, pool *pgxpool.Pool, b sleepingBackend) ordinaryApproval {
	t.Helper()
	ctx := t.Context()
	db := fmt.Sprintf("ordinary_%d", time.Now().UnixNano())
	a := analyzer.New(pool, advisoryConfig(), nil, nil, nil, nil, nil, nopLog)
	a.WithDatabaseName(db)
	f := analyzer.Finding{
		Category: "lock_chain", Severity: "warning", ObjectType: "lock",
		ObjectIdentifier: fmt.Sprintf("pid:%d", b.pid), Title: "Waiting on a synthetic job",
		RecommendedSQL: fmt.Sprintf("SELECT pg_cancel_backend(%d);", b.pid),
		ActionRisk:     "moderate", Detail: map[string]any{
			"pid": b.pid, "query_id": b.queryID, "query": b.query, "query_start": b.queryStart,
			"backend_start": b.backendStart, "app_name": "", "root_blocker_state": "active",
		},
	}
	err := a.RunOutOfCycle(ctx, func(context.Context) (analyzer.OutOfCycle, bool, error) {
		return analyzer.OutOfCycle{Findings: []analyzer.Finding{f},
			Incomplete: []string{f.Category}}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e := withTestStandingGate(New(pool, advisoryConfig(), time.Time{}, nopLog))
	e.emergencyStopFn = func(context.Context) bool { return false }
	e.WithDatabaseName(db)
	q := store.NewActionStore(pool)
	e.WithActionStore(q, "approval")
	candidates := e.actionableRecommendations(ctx)
	if len(candidates) != 1 || candidates[0].FindingID == nil {
		t.Fatalf("wanted one durable candidate, got %d", len(candidates))
	}
	c := candidates[0]
	return ordinaryApproval{e: e, q: q, c: c, f: findingFromCandidate(db, c)}
}

func (o ordinaryApproval) approve(t *testing.T) store.QueuedAction {
	t.Helper()
	ctx := t.Context()
	id, err := o.e.proposeForApproval(ctx, int(*o.c.FindingID), o.f, &o.c)
	if err != nil {
		t.Fatal(err)
	}
	action, err := o.q.Approve(ctx, id, 7)
	if err != nil {
		t.Fatal(err)
	}
	return *action
}

func (o ordinaryApproval) untouched(t *testing.T) {
	t.Helper()
	o.expectSignalState(t, "approved")
}

func (o ordinaryApproval) expectSignalState(t *testing.T, want string) {
	t.Helper()
	var attempts, logs int
	var state string
	err := o.e.pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM sage.execution_attempt WHERE finding_id=$1),
		(SELECT count(*) FROM sage.action_log WHERE finding_id=$1), r.state
		FROM sage.recommendation r WHERE r.id=$2`, *o.c.FindingID, o.c.ID).
		Scan(&attempts, &logs, &state)
	if err != nil || attempts != 0 || logs != 0 || state != want {
		t.Fatalf("stale result attempts=%d logs=%d state=%s err=%v", attempts, logs, state, err)
	}
}

// Model a new observation committed before the recommendation is revised.
// This PID is inert. Even the attempt row and recommendation claim must be absent.
func TestOrdinarySignalApprovedBeforeRefresh(t *testing.T) {
	start := time.Now().UTC().Add(-time.Hour)
	pool, _ := requireDB(t)
	o := newOrdinaryApproval(t, pool, sleepingBackend{pid: 2147483306, backendStart: start,
		queryStart: start.Add(time.Minute), query: "SELECT 1", queryID: 9007199254740993})
	q := o.approve(t)
	_, err := o.e.pool.Exec(t.Context(), `UPDATE sage.findings
		SET detail=jsonb_set(detail,'{query_id}','9007199254740992'::jsonb)
		WHERE id=$1`, q.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			run, err := o.e.RunApprovedAction(t.Context(), q, 7)
			if !errors.Is(err, ErrBackendEvidenceStale) || run.ActionLogID != 0 {
				t.Errorf("stale approval reached execution: run=%+v, err=%v", run, err)
			}
		})
	}
	group.Wait()
	o.untouched(t)
}

func TestOrdinarySignalLegacyQueueRequiresReview(t *testing.T) {
	start := time.Now().UTC().Add(-time.Hour)
	pool, _ := requireDB(t)
	o := newOrdinaryApproval(t, pool, sleepingBackend{pid: 2147483307, backendStart: start,
		queryStart: start.Add(time.Minute), query: "SELECT 1"})
	id, err := o.q.Propose(t.Context(), nil, int(*o.c.FindingID), o.f.RecommendedSQL, "", "moderate")
	if err != nil {
		t.Fatal(err)
	}
	q, err := o.q.Approve(t.Context(), id, 7)
	if err != nil {
		t.Fatal(err)
	}
	run, err := o.e.RunApprovedAction(t.Context(), *q, 7)
	if !errors.Is(err, ErrBackendEvidenceStale) || run.ActionLogID != 0 {
		t.Fatalf("legacy result run=%+v, err=%v", run, err)
	}
	var attempts int
	err = o.e.pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.execution_attempt
		WHERE finding_id=$1`, *o.c.FindingID).Scan(&attempts)
	if err != nil || attempts != 0 {
		t.Fatalf("legacy attempts=%d, err=%v", attempts, err)
	}
}

// Only the test's own sleeping query is eligible. The live SQL still checks
// backend start, query start, application and query text at dispatch.
func TestOrdinarySignalQueueCancelsExactTestSleeper(t *testing.T) {
	pool, _ := requireDB(t)
	b := startSleepingBackend(t, pool, 10)
	o := newOrdinaryApproval(t, pool, b)
	q := o.approve(t)
	run, err := o.e.RunApprovedAction(t.Context(), q, 7)
	if err != nil || run.ActionLogID <= 0 {
		t.Fatalf("exact approval run=%+v err=%v", run, err)
	}
	b.waitCancelled(t)
	current, err := o.q.GetByID(t.Context(), q.ID)
	if err != nil || current.Status != "executed" || current.ActionLogID == nil ||
		int64(*current.ActionLogID) != run.ActionLogID {
		t.Fatalf("queue settlement mismatch, error %v", err)
	}
}

func TestOrdinarySignalRunawayUnicodeEvidence(t *testing.T) {
	cfg := advisoryConfig()
	cfg.Runaway.Enabled = true
	cfg.Runaway.Policies = []config.RunawayPolicy{
		{Name: "test", MaxDurationMinutes: 1, WarnCycles: 1, CancelCycles: 4},
	}
	tracker := NewRunawayTracker(&cfg.Runaway, 0, nopLog)
	start := time.Now().UTC().Add(-time.Hour)
	text := strings.Repeat("\u65e5", 200)
	q := ActiveQuery{PID: 2147483311, BackendStart: start, QueryStart: start.Add(time.Minute),
		Query: text, AppName: "client", Duration: time.Hour, State: "active"}
	var out []analyzer.Finding
	for range 4 {
		out = tracker.Evaluate([]ActiveQuery{q}, nil)
	}
	if len(out) != 1 || out[0].Detail["query"] != text {
		t.Fatal("runaway tracker changed the database's first 200 characters")
	}
}

func TestOrdinarySignalRunawayObservationChangeRearms(t *testing.T) {
	for name, change := range map[string]func(*ActiveQuery){
		"session":     func(q *ActiveQuery) { q.BackendStart = q.BackendStart.Add(time.Microsecond) },
		"application": func(q *ActiveQuery) { q.AppName = "pg_dump" },
		"query ID":    func(q *ActiveQuery) { q.QueryID++ },
		"text":        func(q *ActiveQuery) { q.Query = "SELECT 42" },
	} {
		tracker := NewRunawayTracker(defaultCfg(), 0, nopLog)
		start := time.Now().UTC().Add(-time.Hour)
		q := makeActiveQuery(2147483312, start, "client")
		q.BackendStart = start.Add(-time.Minute)
		var out []analyzer.Finding
		for range 5 {
			out = tracker.Evaluate([]ActiveQuery{q}, nil)
		}
		if len(out) != 1 || out[0].RecommendedSQL == "" {
			t.Fatal("missing setup escalation")
		}
		change(&q)
		if next := tracker.Evaluate([]ActiveQuery{q}, nil); len(next) != 0 {
			t.Errorf("%s replacement inherited an escalation", name)
		}
	}
}
