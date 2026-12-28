package analyzer

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/schema"
)

// Real publisher/subscriber and isolated finding store. Synthetic lifecycle inputs
// exercise rename and replacement deterministically in the serialized analyzer path.
// The dispatcher records local events only. It cannot contact external services.
func TestSignalStateSubscriptionHistory(t *testing.T) {
	f := newSubscriberFixture(t)
	if err := schema.Bootstrap(context.Background(), f.sub); err != nil {
		t.Fatal(err)
	}
	t.Run("live subscription read clock", func(t *testing.T) { checkSignalClock(t, f) })
	tests := map[string]func(*testing.T, *signalHistory){
		"new healthy object":             checkSignalReplacement,
		"suppressed simultaneous rename": checkSuppressedRename,
		"suppressed deletion":            checkSuppressedDeletion,
		"new critical object":            checkSignalCritical,
		"suppressed object":              checkSignalSuppression,
		"rename during incomplete read":  checkSignalRename,
		"legacy name only":               checkSignalLegacy,
		"lag clears during collection":   checkSignalLagRecovery,
		"evidence gaps":                  checkSignalEvidenceGaps,
		"evidence no snapshot":           checkSignalEvidenceNoSnapshot,
		"evidence unchanged name":        checkSignalEvidenceSameName,
		"evidence restart":               checkSignalEvidenceRestart,
		"evidence lag":                   checkSignalEvidenceLag,
		"evidence legacy upgrade":        checkSignalEvidenceUpgrade,
		"evidence unreadable upgrade":    checkSignalEvidenceUnknownUpgrade,
		"evidence critical notices":      checkSignalEvidenceCritical,
	}
	for name, check := range tests {
		t.Run(name, func(t *testing.T) {
			// This database was created exclusively for this test. Separate scenarios.
			mustExec(t, f.sub, "DELETE FROM sage.findings WHERE category IN ($1,$2)",
				"subscription_errors", "subscription_lag")
			a := New(f.sub, phase2Config(), nil, nil, nil, nil, nil, noopLog)
			d := &alertingDispatcher{}
			a.WithDispatcher(d)
			a.WithDatabaseName("orders")
			check(t, &signalHistory{a: a, d: d, at: subT0})
		})
	}
}

func checkSignalClock(t *testing.T, f *subscriberFixture) {
	mustExec(t, f.pub, "INSERT INTO m13_t VALUES (2)")
	waitFor(t, f.sub, "message received", `SELECT EXISTS(
        SELECT 1 FROM pg_stat_subscription
        WHERE subname=$1 AND last_msg_receipt_time IS NOT NULL)`, f.subName)
	before := dbNow(t, f.sub)
	snap := subscriberSnapshot(t, f.sub, f.version)
	after := dbNow(t, f.sub)
	sub := subscriptionNamed(snap, f.subName)
	if sub == nil || sub.LastMsgReceiptTime == nil {
		t.Fatal("missing live receipt")
	}
	data, err := json.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	var row struct {
		ReadAt time.Time `json:"read_at"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		t.Fatal(err)
	}
	if row.ReadAt.Before(before) || row.ReadAt.After(after) ||
		row.ReadAt.Before(*sub.LastMsgReceiptTime) {
		t.Fatalf("subscription read %v outside server interval [%v,%v] or before receipt %v",
			row.ReadAt, before, after, *sub.LastMsgReceiptTime)
	}
}

type signalHistory struct {
	a    *Analyzer
	d    *alertingDispatcher
	at   time.Time
	prev *collector.Snapshot
}

func (h *signalHistory) step(t *testing.T, s ...collector.SubscriptionInfo) []Finding {
	t.Helper()
	return h.feed(t, subSnap(h.at, s...))
}

func (h *signalHistory) feed(t *testing.T, cur *collector.Snapshot) []Finding {
	t.Helper()
	a := h.a
	if !a.claimFreshSnapshot(cur) {
		t.Fatal("unexpected stale fixture")
	}
	a.eval = newCycleEval()
	a.eval.collectedAt = h.at
	var out []Finding
	for _, f := range a.runSnapshotRules(cur, h.prev, false) {
		if f.Category == "subscription_errors" || f.Category == "subscription_lag" {
			out = append(out, f)
		}
	}
	eval := a.eval.resolvable(out)
	cats := map[string]bool{}
	for _, cat := range []string{"subscription_errors", "subscription_lag"} {
		if eval[cat] {
			cats[cat] = true
		}
	}
	if err := a.finalizeCycle(context.Background(), out, cats); err != nil {
		t.Fatal(err)
	}
	h.at = h.at.Add(time.Minute)
	h.prev = cur
	return a.LatestFindings()
}

func signalCritical(t *testing.T, oid uint32) collector.SubscriptionInfo {
	s := signalSub(t, "orders", oid, 1)
	s.Enabled = false
	s.WorkerPID = nil
	return s
}

func (h *signalHistory) open(t *testing.T, s collector.SubscriptionInfo) Finding {
	t.Helper()
	got := h.step(t, s)
	if len(got) != 1 || h.d.count() != 1 || h.d.events[0].Type != "finding_opened" {
		t.Fatalf("want a single published alert, findings=%v events=%v", got, h.d.events)
	}
	return got[0]
}

func checkSignalReplacement(t *testing.T, h *signalHistory) {
	old := h.open(t, signalCritical(t, 10))
	got := h.step(t, signalSub(t, "orders", 11, 0))
	if len(got) != 0 ||
		countFindingRows(t, h.a.pool, old.Category, old.ObjectIdentifier, "resolved") != 1 ||
		h.d.count() != 2 || !h.d.events[1].Resolve ||
		h.d.events[1].DedupKey != h.d.events[0].DedupKey {
		t.Fatalf("healthy replacement did not retire the old alert: %v, %v", got, h.d.events)
	}
}

func checkSignalCritical(t *testing.T, h *signalHistory) {
	old := h.open(t, signalCritical(t, 10))
	next := signalCritical(t, 11)
	next.ApplyErrorCount, next.SyncErrorCount = i64(0), nil
	next.SyncTableErrorCount, next.SyncSeqErrorCount = i64(0), i64(1)
	got := h.step(t, next)
	if len(got) != 1 || got[0].ObjectIdentifier == old.ObjectIdentifier ||
		got[0].Detail["manual_sql"] != nil || got[0].Detail["subscription"] != "orders" ||
		got[0].Detail["subscription_oid"] != uint32(11) || h.d.count() != 3 ||
		h.d.events[1].Type != "finding_opened" ||
		h.d.events[1].DedupKey == h.d.events[0].DedupKey ||
		h.d.events[2].DedupKey != h.d.events[0].DedupKey || !h.d.events[2].Resolve {
		t.Fatalf("replacement needs a new page and retirement of old page: %v %v",
			got, h.d.events)
	}
}

func checkSignalSuppression(t *testing.T, h *signalHistory) {
	s := signalCritical(t, 10)
	old := h.open(t, s)
	suppressFinding(t, h.a.pool, old.Category, old.ObjectIdentifier)
	s.Name = "renamed"
	if got := h.step(t, s); len(got) != 0 {
		t.Errorf("rename escaped suppression: %v", got)
	}
	got := h.step(t, signalCritical(t, 11))
	if len(got) != 1 || got[0].ObjectIdentifier == old.ObjectIdentifier || h.d.count() != 2 ||
		countFindingRows(t, h.a.pool, old.Category, old.ObjectIdentifier, "suppressed") != 1 {
		t.Fatalf("suppression transferred to replacement or history lost: %v %v", got, h.d.events)
	}
}

func signalOpenRow(t *testing.T, pool *pgxpool.Pool, f Finding) (int64, string, string) {
	t.Helper()
	var id int64
	var name, sql string
	err := pool.QueryRow(context.Background(), `SELECT id,detail->>'subscription',
        COALESCE(detail->>'manual_sql','') FROM sage.findings
        WHERE category=$1 AND object_identifier=$2 AND status='open'`,
		f.Category, f.ObjectIdentifier).Scan(&id, &name, &sql)
	if err != nil {
		t.Fatalf("open finding %s: %v", f.ObjectIdentifier, err)
	}
	return id, name, sql
}

func checkSignalRename(t *testing.T, h *signalHistory) {
	s := signalCritical(t, 10)
	old := h.open(t, s)
	id, _, _ := signalOpenRow(t, h.a.pool, old)
	s.Name = `stock"new`
	s.ApplyErrorCount = nil
	if got := h.step(t, s); len(got) != 0 || h.d.count() != 1 {
		t.Fatalf("unknown counters changed the alert: %v %v", got, h.d.events)
	}
	same, name, sql := signalOpenRow(t, h.a.pool, old)
	if same != id || name != s.Name || strings.Contains(sql, "orders") {
		t.Fatalf("held alert must not suggest changing the old name: %d %q %q", same, name, sql)
	}
	s.ApplyErrorCount = i64(1)
	got := h.step(t, s)
	same, name, sql = signalOpenRow(t, h.a.pool, old)
	if len(got) != 1 || got[0].ObjectIdentifier != old.ObjectIdentifier || id != same ||
		name != s.Name || !strings.Contains(sql, `"stock""new" ENABLE`) || h.d.count() != 1 {
		t.Fatalf("rename split alert or left stale advice: %v, %q, %v", got, sql, h.d.events)
	}
}

func checkSignalLegacy(t *testing.T, h *signalHistory) {
	old := h.open(t, signalCritical(t, 0))
	if old.ObjectIdentifier != "subscription:orders" {
		t.Fatalf("legacy identity %+v", old)
	}
	suppressFinding(t, h.a.pool, old.Category, old.ObjectIdentifier)
	if got := h.step(t, signalCritical(t, 0)); len(got) != 0 {
		t.Fatal("legacy suppression lost")
	}
	got := h.step(t, signalCritical(t, 11))
	if len(got) != 1 || got[0].ObjectIdentifier == old.ObjectIdentifier {
		t.Fatalf("legacy name alone cannot suppress a measured object: %v", got)
	}
}

func checkSignalLagRecovery(t *testing.T, h *signalHistory) {
	s := signalSub(t, "orders", 10, 0)
	s.LastMsgReceiptTime = timePtr(h.at.Add(-6 * time.Minute))
	s.LatestEndTime = s.LastMsgReceiptTime
	old := h.open(t, s)
	if old.Category != "subscription_lag" {
		t.Fatalf("expected lag: %+v", old)
	}
	s.LastMsgReceiptTime = timePtr(h.at.Add(10 * time.Millisecond))
	s = signalReadAt(t, s, h.at.Add(20*time.Millisecond))
	got := h.step(t, s)
	if len(got) != 0 || h.d.count() != 2 || !h.d.events[1].Resolve ||
		countFindingRows(t, h.a.pool, old.Category, old.ObjectIdentifier, "resolved") != 1 {
		t.Fatalf("receipt earlier than read time must resolve lag: %v %v", got, h.d.events)
	}
}
