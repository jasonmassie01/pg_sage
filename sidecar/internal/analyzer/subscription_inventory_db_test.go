package analyzer

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Independent analyzer instances on one owned database. Interleave their
// actual collection, finding, publication and clearance phases explicitly.
type stagedInventory struct {
	h    *signalHistory
	all  []Finding
	cats map[string]bool
}

func newInventoryHistory(t *testing.T) *signalHistory {
	t.Helper()
	return inventoryHistoryOn(t, testdb.CreateDatabase(t, "signal_inventory"))
}

func inventoryHistoryOn(t *testing.T, dsn string) *signalHistory {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return inventoryWriter(pool, 500)
}

func inventoryWriter(pool *pgxpool.Pool, timeout int) *signalHistory {
	cfg := phase2Config()
	cfg.Safety.QueryTimeoutMs = timeout
	h := &signalHistory{d: &alertingDispatcher{}}
	h.a = New(pool, cfg, nil, nil, nil, nil, nil, noopLog)
	h.a.WithDispatcher(h.d)
	h.a.WithDatabaseName("orders")
	return h
}

func stageInventory(t *testing.T, h *signalHistory, tick int,
	subs ...collector.SubscriptionInfo) stagedInventory {
	t.Helper()
	cur := subSnap(subT0.Add(time.Duration(tick)*time.Second), subs...)
	a := h.a
	if !a.claimFreshSnapshot(cur) {
		t.Fatal("invalid test clock")
	}
	a.eval = newCycleEval()
	a.loadCycleInputs(context.Background(), cur)
	v := stagedInventory{h: h, cats: map[string]bool{}}
	for _, f := range a.runSnapshotRules(cur, h.prev, false) {
		if f.Category == "subscription_errors" || f.Category == "subscription_lag" {
			v.all = append(v.all, f)
		}
	}
	eval := a.eval.resolvable(v.all)
	for _, c := range []string{"subscription_errors", "subscription_lag"} {
		if eval[c] {
			v.cats[c] = true
		}
	}
	h.prev = cur
	return v
}

func (v stagedInventory) commit(t *testing.T) {
	t.Helper()
	if err := v.h.a.finalizeCycle(context.Background(), v.all, v.cats); err != nil {
		t.Fatal(err)
	}
}

func (v stagedInventory) stale(t *testing.T) {
	t.Helper()
	err := v.h.a.finalizeCycle(context.Background(), v.all, v.cats)
	if err != nil && !strings.Contains(err.Error(), "superseded") &&
		!strings.Contains(err.Error(), "stale") {
		t.Errorf("unexpected stale-cycle error %v", err)
	}
	if v.h.d.count() != 0 {
		t.Errorf("stale writer dispatched %v", v.h.d.events)
	}
}

func latestInventoryEvidence(t *testing.T, h *signalHistory, oid uint32, want int) string {
	t.Helper()
	var body string
	var count int
	err := h.a.pool.QueryRow(context.Background(), `SELECT to_jsonb(f)::text, o.apply_count
	    FROM sage.findings f JOIN sage.subscription_observation o
	      ON f.object_identifier='subscription-oid:' || o.subscription_oid::text
	    WHERE o.subscription_oid=$1 AND f.category='subscription_errors' AND f.status='open'
	    AND NOT COALESCE((f.detail->>'evidence_pending')::bool,false)
	    AND f.detail ? 'manual_sql'`, oid).Scan(&body, &count)
	if err != nil || count != want {
		t.Fatalf("OID %d lost current evidence: count=%d want=%d err=%v", oid, count, want, err)
	}
	return body
}

// The inventory revision belongs to one monitored database, even when
// the catalog is empty. Restart and bootstrap preserve the latest clock.
func TestSignalInventorySingleRow(t *testing.T) {
	h := newInventoryHistory(t)
	ctx, pool := context.Background(), h.a.pool
	s := signalCritical(t, 70)
	stageInventory(t, h, 1, s).commit(t)
	stageInventory(t, h, 2).commit(t)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var n int
	var revision int64
	var at time.Time
	err := pool.QueryRow(ctx, `SELECT count(*),min(revision),max(observed_at)
	    FROM sage.subscription_inventory`).Scan(&n, &revision, &at)
	if err != nil || n != 1 || revision < 2 || !at.Equal(subT0.Add(2*time.Second)) {
		t.Fatalf("inventory lost: rows=%d revision=%d at=%v err=%v", n, revision, at, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO sage.subscription_inventory
	    (singleton,revision,observed_at) VALUES(false,1,now())`); err == nil {
		t.Fatal("inventory admitted a second row")
	}
	if _, err := pool.Exec(ctx, "UPDATE sage.subscription_inventory SET revision=-1"); err == nil {
		t.Fatal("inventory accepted an invalid revision")
	}
}

func TestSignalInventoryQuietOvertaken(t *testing.T) {
	for _, phase := range []string{"before save", "before reconciliation", "counter gap"} {
		t.Run(phase, func(t *testing.T) {
			h := newInventoryHistory(t)
			s := signalSub(t, "orders", 41, 5)
			stageInventory(t, h, 1, s).commit(t)
			old := inventoryWriter(h.a.pool, 500)
			before := s
			if phase == "counter gap" {
				before.Name, before.ApplyErrorCount = "previous", nil
			}
			late := stageInventory(t, old, 2, before)
			if phase == "before reconciliation" {
				_, write, filter := old.a.persistFindings(context.Background(), late.all)
				if write != nil || filter != nil {
					t.Fatalf("stage quiet writer: %v %v", write, filter)
				}
			}
			s.ApplyErrorCount = i64(6)
			stageInventory(t, h, 3, s).commit(t)
			fresh := latestInventoryEvidence(t, h, 41, 6)
			if phase == "before reconciliation" {
				finishOldReconciliation(t, late)
			} else {
				late.stale(t)
			}
			if latestInventoryEvidence(t, h, 41, 6) != fresh || h.d.count() != 1 {
				t.Errorf("older writer rewrote current evidence")
			}
			stageInventory(t, h, 4, s).commit(t)
			if h.d.count() != 2 || !h.d.events[1].Resolve {
				t.Errorf("fresh quiet reading failed to close the original route: %+v", h.d.events)
			}
		})
	}
}

func finishOldReconciliation(t *testing.T, v stagedInventory) {
	t.Helper()
	a, ctx := v.h.a, context.Background()
	err := a.reconcileSubscriptions(ctx, v.all, v.cats, true)
	if err != nil && !strings.Contains(err.Error(), "superseded") {
		t.Errorf("unexpected reconciliation error: %v", err)
	}
	a.resolveCleared(ctx, v.all, v.cats)
	if v.h.d.count() != 0 {
		t.Errorf("old reconciliation closed a newer finding: %v", v.h.d.events)
	}
}

func TestSignalInventoryLateAbsence(t *testing.T) {
	for _, loadLate := range []bool{false, true} {
		t.Run(fmt.Sprintf("late_load_%t", loadLate), func(t *testing.T) {
			h := newInventoryHistory(t)
			old := inventoryWriter(h.a.pool, 500)
			s := signalSub(t, "orders", 42, 5)
			stageInventory(t, h, 2, s).commit(t)
			var absence stagedInventory
			if !loadLate {
				absence = stageInventory(t, old, 3)
			}
			s.ApplyErrorCount = i64(6)
			stageInventory(t, h, 4, s).commit(t)
			fresh := latestInventoryEvidence(t, h, 42, 6)
			if loadLate {
				absence = stageInventory(t, old, 1)
			}
			absence.stale(t)
			if latestInventoryEvidence(t, h, 42, 6) != fresh {
				t.Fatal("late absence rewrote a live finding")
			}
			stageInventory(t, h, 5).commit(t)
			var n int
			err := h.a.pool.QueryRow(context.Background(), `SELECT count(*)
			    FROM sage.subscription_observation WHERE subscription_oid=42`).Scan(&n)
			if err != nil || n != 0 || h.d.count() != 2 {
				t.Fatalf("fresh absence: checkpoints=%d err=%v events=%v", n, err, h.d.events)
			}
			assertSignalRetirement(t, h.d.events[0], h.d.events[1])
		})
	}
}

func TestSignalInventoryScopedFailure(t *testing.T) {
	for _, category := range []string{"subscription_errors", "budget_control"} {
		t.Run(category, func(t *testing.T) {
			h := newInventoryHistory(t)
			s, other := signalCritical(t, 51), signalCritical(t, 52)
			other.Name = "warehouse"
			v := stageInventory(t, h, 1, s, other)
			if len(v.all) != 2 {
				t.Fatalf("expected two critical findings: %v", v.all)
			}
			if category == "subscription_errors" {
				v.all[1].Detail["malformed"] = math.NaN()
			} else {
				v.all = append(v.all, Finding{Category: category, ObjectIdentifier: "unrelated",
					Detail: map[string]any{"malformed": math.NaN()}})
			}
			err := h.a.finalizeCycle(context.Background(), v.all, v.cats)
			if err == nil || !strings.Contains(err.Error(), "NaN") {
				t.Fatalf("expected the independent row failure: %v", err)
			}
			latestInventoryEvidence(t, h, 51, 1)
			want := 1
			if category == "budget_control" {
				want = 2
				latestInventoryEvidence(t, h, 52, 1)
			}
			if h.d.count() != want {
				t.Fatalf("wanted %d successful alerts, got %v", want, h.d.events)
			}
			stageInventory(t, h, 2, s, other).commit(t)
			latestInventoryEvidence(t, h, 52, 1)
			if h.d.count() != 2 {
				t.Errorf("retry lost or duplicated openings: %v", h.d.events)
			}
		})
	}
}

func TestSignalInventoryLosingWriter(t *testing.T) {
	h := newInventoryHistory(t)
	s := signalSub(t, "orders", 43, 5)
	stageInventory(t, h, 1, s).commit(t)
	s.ApplyErrorCount = i64(6)
	loser := stageInventory(t, inventoryWriter(h.a.pool, 500), 2, s)
	stageInventory(t, h, 3, s).commit(t)
	fresh := latestInventoryEvidence(t, h, 43, 6)
	loser.stale(t)
	if latestInventoryEvidence(t, h, 43, 6) != fresh {
		t.Error("competing writer withdrew the winner's evidence")
	}
	for _, f := range loser.h.a.LatestFindings() {
		if f.Detail["manual_sql"] != nil || f.Detail["evidence_pending"] != true {
			t.Errorf("loser published stale actionable guidance: %+v", f)
		}
	}
}

func TestSignalInventoryDisabledLag(t *testing.T) {
	for _, counters := range []bool{false, true} {
		t.Run(fmt.Sprintf("counters_%t", counters), func(t *testing.T) {
			h := newInventoryHistory(t)
			s := signalSub(t, "orders", 44, 0)
			s.WorkerPID = nil
			if !counters {
				s.ApplyErrorCount, s.SyncErrorCount = nil, nil
			}
			stageInventory(t, h, 1, s).commit(t)
			stageInventory(t, h, 2, s).commit(t)
			if h.d.count() != 1 || h.d.events[0].Data["category"] != "subscription_lag" {
				t.Fatalf("no-worker alert missing: %+v", h.d.events)
			}
			s.Enabled = false
			stageInventory(t, h, 3, s).commit(t)
			if h.d.count() != 2 {
				t.Fatalf("disabled subscription left an active lag alert: %v", h.d.events)
			}
			assertSignalRetirement(t, h.d.events[0], h.d.events[1])
			var reason string
			err := h.a.pool.QueryRow(context.Background(), `SELECT detail->>'resolution'
			    FROM sage.findings WHERE category='subscription_lag' AND status='resolved'
			    AND object_identifier='subscription-oid:44'`).Scan(&reason)
			if err != nil || reason != "identity_retired" {
				t.Errorf("paused replication was recorded as recovered: %q %v", reason, err)
			}
		})
	}
}

func TestSignalInventoryReviewLegacySuppression(t *testing.T) {
	h := newInventoryHistory(t)
	s := signalCritical(t, 45)
	mustExec(t, h.a.pool, `INSERT INTO sage.findings
	    (category,object_identifier,status,severity,title,detail)
	    VALUES ('subscription_errors','subscription:orders','suppressed','critical',
	        'old operator decision','{"subscription":"orders"}')`)
	stageInventory(t, h, 1, s).commit(t)
	f := h.a.LatestFindings()
	if len(f) != 1 || f[0].ObjectIdentifier != "subscription-oid:45" || h.d.count() != 1 {
		t.Fatalf("legacy suppression muted an unproven OID: %v %v", f, h.d.events)
	}
	var review bool
	var advice string
	err := h.a.pool.QueryRow(context.Background(), `SELECT
	    COALESCE((detail->>'legacy_suppression_review')::bool,false), recommendation
	    FROM sage.findings WHERE object_identifier='subscription-oid:45' AND status='open'`).
		Scan(&review, &advice)
	if err != nil || !review || f[0].Detail["legacy_suppression_review"] != true ||
		!strings.Contains(strings.ToLower(advice), "suppression") ||
		!strings.Contains(advice, "OID") {
		t.Errorf("operator was not prompted to review a name-only mute: %q %v", advice, err)
	}
	_, projected := SubscriptionReport(f[0].Category, f[0].Detail)
	if !strings.Contains(projected, "OID") || !strings.Contains(projected, "suppression") {
		t.Errorf("operator-facing guidance omitted suppression review: %q", projected)
	}
	if countFindingRows(t, h.a.pool, "subscription_errors", "subscription:orders",
		"suppressed") != 1 {
		t.Error("name-only suppression was changed")
	}
	s.Name = "renamed"
	stageInventory(t, h, 2, s).commit(t)
	if next := h.a.LatestFindings(); len(next) != 1 ||
		next[0].Detail["legacy_suppression_review"] == true {
		t.Errorf("renamed object retained obsolete review flag: %v", next)
	}
}
