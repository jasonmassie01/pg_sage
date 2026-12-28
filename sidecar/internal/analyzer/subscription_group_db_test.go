package analyzer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func groupedSignalFixture(t *testing.T) (*signalHistory, []collector.SubscriptionInfo) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "signal_group"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	h := &signalHistory{d: &alertingDispatcher{}, at: subT0}
	h.a = New(pool, phase2Config(), nil, nil, nil, nil, nil, noopLog)
	h.a.WithDispatcher(h.d)
	h.a.WithDatabaseName("orders")
	var subs []collector.SubscriptionInfo
	for oid := uint32(91); oid <= 94; oid++ {
		subs = append(subs, signalSub(t, fmt.Sprintf("orders_%d", oid), oid, 0))
	}
	h.readCounters(t, subs...)
	for i := range subs {
		subs[i].ApplyErrorCount = i64(1)
	}
	return h, subs
}

type signalWriteResult struct {
	pages int
	err   error
}

func prepareGroupWriter(t *testing.T, h *signalHistory,
	subs []collector.SubscriptionInfo) func() signalWriteResult {
	t.Helper()
	ctx := context.Background()
	a := New(h.a.pool, phase2Config(), nil, nil, nil, nil, nil, noopLog)
	d := &alertingDispatcher{}
	a.WithDispatcher(d)
	a.WithDatabaseName("orders")
	cur := subSnap(h.at, subs...)
	a.eval = newCycleEval()
	a.loadCycleInputs(ctx, cur)
	var alerts []Finding
	for _, f := range a.runSnapshotRules(cur, h.prev, false) {
		if f.Category == "subscription_errors" {
			alerts = append(alerts, f)
		}
	}
	if len(alerts) != 4 {
		t.Fatalf("expected all writers to see the same four changes: %v", alerts)
	}
	return func() signalWriteResult {
		_, writeErr, filterErr := a.persistFindings(ctx, alerts)
		return signalWriteResult{pages: d.count(), err: errors.Join(writeErr, filterErr)}
	}
}

// Two analyzers see the same predecessor. Fresh identities should require
// only one commit including their checkpoints. A prior operator decision
// in that same sample must still take the normal suppression path.
func TestSignalContinuityObservationGroup(t *testing.T) {
	h, subs := groupedSignalFixture(t)
	pool := h.a.pool
	mustExec(t, pool, `INSERT INTO sage.findings
	    (category,object_identifier,status,severity,title,detail)
	    VALUES ('subscription_errors','subscription-oid:94','suppressed','warning','paused','{}')`)
	writers := []func() signalWriteResult{
		prepareGroupWriter(t, h, subs), prepareGroupWriter(t, h, subs)}
	start, done := make(chan struct{}), make(chan signalWriteResult, len(writers))
	for _, write := range writers {
		go func() {
			<-start
			done <- write()
		}()
	}
	close(start)
	x, y := <-done, <-done
	if x.err != nil {
		x, y = y, x
	}
	if x.err != nil || x.pages != 3 || y.err == nil || y.pages != 0 ||
		!strings.Contains(y.err.Error(), "superseded") {
		t.Errorf("one writer must own the changes: %v %v", x, y)
	}
	var rows, commits int
	err := pool.QueryRow(context.Background(), `SELECT count(*),count(DISTINCT version)
	    FROM (
	        SELECT xmin::text AS version FROM sage.findings
	        WHERE category='subscription_errors' AND status='open' AND occurrence_count=1
	        UNION ALL SELECT xmin::text FROM sage.subscription_observation
	        WHERE subscription_oid IN (91,92,93) AND apply_count=1
	    ) AS written`).Scan(&rows, &commits)
	if err != nil || rows != 6 || commits != 1 {
		t.Errorf("fresh identities: %d rows from %d commits, want 6 from 1: %v", rows, commits, err)
	}
	if countFindingRows(t, pool, "subscription_errors", "subscription-oid:94", "suppressed") != 1 {
		t.Error("operator suppression changed")
	}
}

// The writer with the later collection time read its predecessor before
// the first writer committed. A newer clock alone cannot prove a new error.
func TestSignalContinuityObservationGroupStalePredecessor(t *testing.T) {
	h, subs := groupedSignalFixture(t)
	first := prepareGroupWriter(t, h, subs)
	h.at = h.at.Add(time.Second)
	later := prepareGroupWriter(t, h, subs)
	if x := first(); x.err != nil || x.pages != 4 {
		t.Fatalf("first write failed: %+v", x)
	}
	y := later()
	if y.pages != 0 || (y.err != nil && !strings.Contains(y.err.Error(), "superseded")) {
		t.Errorf("unexpected response to the stale predecessor: %+v", y)
	}
	for _, s := range subs {
		assertSignalDelta(t, h, subscriptionKey(s), "apply_error_count_delta", 1, 1, "open")
	}
	// A real increase on the next complete read still counts once.
	h.at = h.at.Add(time.Minute)
	for i := range subs {
		subs[i].ApplyErrorCount = i64(2)
	}
	h.readCounters(t, subs...)
	for _, s := range subs {
		assertSignalDelta(t, h, subscriptionKey(s), "apply_error_count_delta", 1, 2, "open")
	}
}

// A sequence survives rollback. Replaying the rejected row inside the
// same call would hide the failure. Retry it only on the next reading.
func TestSignalContinuityObservationGroupRollback(t *testing.T) {
	h, subs := groupedSignalFixture(t)
	pool := h.a.pool
	mustExec(t, pool, `CREATE SEQUENCE public.group_attempt;
	    CREATE FUNCTION public.reject_one_group() RETURNS trigger LANGUAGE plpgsql AS $$
	    BEGIN
	        IF nextval('public.group_attempt') = 1 THEN
	            RAISE EXCEPTION 'one rejection';
	        END IF;
	        RETURN NEW;
	    END $$;
	    CREATE TRIGGER reject_group BEFORE INSERT ON sage.findings
	    FOR EACH ROW WHEN (NEW.object_identifier='subscription-oid:92')
	    EXECUTE FUNCTION public.reject_one_group()`)
	err := h.attempt(t, subs...)
	if err == nil || !strings.Contains(err.Error(), "one rejection") || h.d.count() != 3 {
		t.Fatalf("wanted one failure and three independent openings: %v, %+v", err, h.d.events)
	}
	var prior int
	err = pool.QueryRow(context.Background(), `SELECT apply_count
	    FROM sage.subscription_observation WHERE subscription_oid=92`).Scan(&prior)
	if err != nil || prior != 0 ||
		countFindingRows(t, pool, "subscription_errors", "subscription-oid:92", "open") != 0 {
		t.Fatalf("the failed row was acknowledged or retried early: %d %v", prior, err)
	}
	h.at = h.at.Add(time.Minute)
	restartSignalAnalyzer(h)
	h.readCounters(t, subs...)
	for _, s := range subs {
		status := "resolved"
		if s.OID == 92 {
			status = "open"
		}
		assertSignalDelta(t, h, subscriptionKey(s), "apply_error_count_delta", 1, 1, status)
	}
}
