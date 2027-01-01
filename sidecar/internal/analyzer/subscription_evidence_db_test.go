package analyzer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/notify"
)

// Stored history is the operator's evidence. The serialized analyzer may
// withdraw unsafe guidance, but cannot pretend it saw a fresh observation.
type signalStamp struct {
	id            int64
	created, seen time.Time
	count         int
	key, severity string
}

func signalStampOf(t *testing.T, h *signalHistory, f Finding) signalStamp {
	t.Helper()
	var row signalStamp
	err := h.a.pool.QueryRow(context.Background(), `SELECT id, created_at, last_seen,
        occurrence_count, object_identifier, severity FROM sage.findings
        WHERE category=$1 AND object_identifier=$2 AND status='open'`,
		f.Category, f.ObjectIdentifier).Scan(&row.id, &row.created, &row.seen,
		&row.count, &row.key, &row.severity)
	if err != nil {
		t.Fatalf("expected identity to remain open: %v", err)
	}
	return row
}

func checkSignalHistoryRow(t *testing.T, h *signalHistory, stamp signalStamp,
	status string, pending, retired bool) {
	t.Helper()
	var actual, title, next string
	var actionable, waiting, closed bool
	err := h.a.pool.QueryRow(context.Background(), `SELECT status, title,
        COALESCE(recommendation,''),
        (detail ? 'manual_sql' OR detail ? 'approval_required'
            OR COALESCE(recommended_sql,'')<>'' OR COALESCE(rollback_sql,'')<>''),
        COALESCE((detail->>'evidence_pending')::bool,false),
        COALESCE(detail->>'resolution'='identity_retired',false)
        FROM sage.findings WHERE id=$1`, stamp.id).
		Scan(&actual, &title, &next, &actionable, &waiting, &closed)
	if err != nil || actual != status || actionable || waiting != pending || closed != retired {
		t.Errorf("status=%q advice=%v pending=%v retired=%v error=%v",
			actual, actionable, waiting, closed, err)
	}
	if pending && (next == "" || strings.Contains(next, "re-enabling") ||
		strings.Contains(next, "Skipping a transaction") || strings.Contains(title, "is disabled")) {
		t.Errorf("pending alert still recommends an unverified change: %q %q", title, next)
	}
}

func assertSignalHold(t *testing.T, h *signalHistory, f Finding, before signalStamp) {
	t.Helper()
	if after := signalStampOf(t, h, f); before != after || h.d.count() != 1 {
		t.Fatalf("hold changed history or paged: %+v => %+v %v", before, after, h.d.events)
	}
	checkSignalHistoryRow(t, h, before, "open", true, false)
}

// A failed collector can supply no snapshot at all. This exits the
// analyzer before the normal rule and persistence phases.
func checkSignalEvidenceNoSnapshot(t *testing.T, h *signalHistory) {
	s := signalCritical(t, 10)
	f := h.open(t, s)
	stamp := signalStampOf(t, h, f)
	h.a.collector = collector.New(h.a.pool, h.a.cfg, 190000, noopLog)
	for range 2 {
		if err := h.a.cycle(context.Background()); !errors.Is(err, errNoSnapshot) {
			t.Fatalf("cycle result: %v", err)
		}
		assertSignalHold(t, h, f, stamp)
		got := h.a.LatestFindings()
		if len(got) != 1 || got[0].ObjectIdentifier != f.ObjectIdentifier ||
			got[0].Detail["manual_sql"] != nil || got[0].Detail["evidence_pending"] != true {
			t.Errorf("cached advice from a blind cycle: %+v", got)
		}
	}
	s.Enabled, s.WorkerPID, s.LatestEndTime = true, i32(44), timePtr(h.at)
	h.step(t, s)
	assertSignalRecovery(t, h, stamp)
}

func checkSignalEvidenceGaps(t *testing.T, h *signalHistory) {
	s := signalCritical(t, 10)
	f := h.open(t, s)
	original := signalStampOf(t, h, f)
	for _, reason := range []string{"overflow at row 201", "overflow at row 201", "timeout", ""} {
		cur := &collector.Snapshot{CollectedAt: h.at}
		if reason != "" {
			cur.Unavailable = map[string]string{"subscriptions": reason}
		}
		if got := h.feed(t, cur); len(got) != 0 {
			t.Fatalf("unavailable snapshot emitted findings: %v", got)
		}
		assertSignalHold(t, h, f, original)
	}
	s.Name = "archive"
	replacement := signalCritical(t, 11)
	replacement.ApplyErrorCount = i64(0)
	got := h.step(t, s, replacement)
	id, name, sql := signalOpenRow(t, h.a.pool, f)
	if len(got) != 1 || got[0].ObjectIdentifier != original.key || id != original.id ||
		name != "archive" || !strings.Contains(sql, `"archive" ENABLE`) || h.d.count() != 1 {
		t.Fatalf("fresh evidence failed to renew original: %+v %q %q %v", got, name, sql, h.d.events)
	}
	s.Enabled, s.WorkerPID, s.LatestEndTime = true, i32(44), timePtr(h.at)
	h.step(t, s, replacement)
	h.step(t, s, replacement)
	assertSignalRecovery(t, h, original)
}

func assertSignalRecovery(t *testing.T, h *signalHistory, original signalStamp) {
	t.Helper()
	checkSignalHistoryRow(t, h, original, "resolved", false, false)
	if h.d.count() != 2 || !h.d.events[1].Resolve ||
		h.d.events[1].DedupKey != h.d.events[0].DedupKey ||
		!strings.Contains(h.d.events[1].Body, "no longer detected") {
		t.Fatalf("expected exactly one measured recovery: %v", h.d.events)
	}
}

func checkSignalEvidenceSameName(t *testing.T, h *signalHistory) {
	s := signalCritical(t, 10)
	f := h.open(t, s)
	original := signalStampOf(t, h, f)
	s = signalSub(t, "orders", 10, 1)
	s.ApplyErrorCount = nil
	h.step(t, s)
	assertSignalHold(t, h, f, original)
	s.ApplyErrorCount = i64(1)
	h.step(t, s)
	assertSignalRecovery(t, h, original)
}

func restartSignalAnalyzer(h *signalHistory) {
	h.a = New(h.a.pool, phase2Config(), nil, nil, nil, nil, nil, noopLog)
	h.a.WithDispatcher(h.d)
	h.a.WithDatabaseName("orders")
	h.prev = nil
}

// h.step bypasses loadCycleInputs. Without a durable predecessor the first
// sample after restart must still hold. signalRestartIncrement exercises
// the full cycle and requires the measured +1 when a predecessor exists.
func checkSignalEvidenceRestart(t *testing.T, h *signalHistory) {
	s := signalSub(t, "orders", 10, 0)
	h.step(t, s)
	s.ApplyErrorCount = i64(1)
	f := h.open(t, s)
	original := signalStampOf(t, h, f)
	restartSignalAnalyzer(h)
	s.ApplyErrorCount = i64(2)
	h.step(t, s)
	assertSignalHold(t, h, f, original)
	h.step(t, s)
	assertSignalRecovery(t, h, original)
}

func checkSignalEvidenceLag(t *testing.T, h *signalHistory) {
	s := signalSub(t, "orders", 10, 0)
	s.LatestEndTime = timePtr(h.at.Add(-10 * time.Minute))
	f := h.open(t, s)
	original := signalStampOf(t, h, f)
	s.LatestEndTime = nil
	h.step(t, s)
	assertSignalHold(t, h, f, original)
	s.LatestEndTime = timePtr(h.at)
	h.step(t, s)
	assertSignalRecovery(t, h, original)
}

func checkSignalEvidenceUpgrade(t *testing.T, h *signalHistory) {
	checkSignalTransition(t, h, false)
}

func checkSignalEvidenceUnknownUpgrade(t *testing.T, h *signalHistory) {
	checkSignalTransition(t, h, true)
}

func checkSignalTransition(t *testing.T, h *signalHistory, unknown bool) {
	s := liveSub("orders", 0)
	h.step(t, s)
	s.ApplyErrorCount = i64(1)
	old := h.open(t, s)
	before := signalStampOf(t, h, old)
	restartSignalAnalyzer(h)
	s = signalSub(t, "orders", 10, 2)
	if unknown {
		s.ApplyErrorCount = nil
		h.step(t, s)
		assertSignalHold(t, h, old, before)
		s.ApplyErrorCount = i64(2)
	}
	h.step(t, s)
	assertSignalHold(t, h, old, before)
	s.ApplyErrorCount = i64(3)
	s.LatestEndTime = timePtr(h.at)
	next := h.step(t, s)
	if len(next) != 1 || next[0].ObjectIdentifier != "subscription-oid:10" ||
		next[0].Detail["error_count_delta"] != int64(1) || h.d.count() != 3 ||
		h.d.events[1].Resolve || h.d.events[1].DedupKey == h.d.events[0].DedupKey {
		t.Fatalf("new identity must start from its own observations: %v %v", next, h.d.events)
	}
	checkSignalHistoryRow(t, h, before, "resolved", false, true)
	assertSignalRetirement(t, h.d.events[0], h.d.events[2])
	h.step(t, s)
	if h.d.count() != 4 || !h.d.events[3].Resolve ||
		h.d.events[3].DedupKey != h.d.events[1].DedupKey ||
		!strings.Contains(h.d.events[3].Body, "no longer detected") {
		t.Fatalf("no independent confirmation of OID recovery: %v", h.d.events)
	}
}

func assertSignalRetirement(t *testing.T, opened, retired notify.Event) {
	t.Helper()
	if !retired.Resolve || retired.DedupKey != opened.DedupKey ||
		retired.Data["resolution"] != "identity_retired" ||
		strings.Contains(retired.Subject, "Resolved") ||
		strings.Contains(retired.Body, "no longer detected") ||
		!strings.Contains(strings.ToLower(retired.Subject), "retired") || retired.Body == "" {
		t.Errorf("unverified identity was reported as recovery: %+v", retired)
	}
}

func checkSignalEvidenceCritical(t *testing.T, h *signalHistory) {
	d := &mockDispatcher{}
	h.a.WithDispatcher(d)
	got := h.step(t, signalCritical(t, 10))
	if len(got) != 1 || d.count() != 1 {
		t.Fatalf("first alert missing: %+v %+v", got, d.events)
	}
	if strings.Contains(d.events[0].Body, "ALTER SUBSCRIPTION") ||
		strings.Contains(d.events[0].Body, "approval_required") {
		t.Errorf("durable page recycles a name-bound command: %+v", d.events[0])
	}
	row := signalStampOf(t, h, got[0])
	h.step(t, signalSub(t, "orders", 11, 0))
	if d.count() != 2 {
		t.Fatalf("replacement needs to close prior page: %+v", d.events)
	}
	assertSignalRetirement(t, d.events[0], d.events[1])
	checkSignalHistoryRow(t, h, row, "resolved", false, true)
}
