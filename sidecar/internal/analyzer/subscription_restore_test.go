package analyzer

import (
	"context"
	"testing"
	"time"
)

// Extend the real subscription store fixture with a simultaneous rename and
// replacement. A captured local dispatcher lets us detect duplicate pages.
func checkSuppressedRename(t *testing.T, h *signalHistory) {
	initial := signalCritical(t, 10)
	old := h.open(t, initial)
	suppressFinding(t, h.a.pool, old.Category, old.ObjectIdentifier)
	initial.Name = "archive"
	other := signalCritical(t, 11)
	other.ApplyErrorCount, other.SyncErrorCount = i64(0), nil
	other.SyncTableErrorCount, other.SyncSeqErrorCount = i64(0), i64(1)
	got := h.step(t, initial, other)
	if len(got) != 1 || got[0].Detail["subscription_oid"] != uint32(11) ||
		got[0].Detail["manual_sql"] != nil || h.d.count() != 2 {
		t.Fatalf("expected a single new synchronization page, got %v %v", got, h.d.events)
	}
	assertRetiredAdvice(t, h, old, "archive")
	h.step(t, other)
	assertRetiredAdvice(t, h, old, "archive")
	if h.d.count() != 2 {
		t.Fatalf("suppressed rename or deletion paged again: %+v", h.d.events)
	}
}

func assertRetiredAdvice(t *testing.T, h *signalHistory, f Finding, expectedName string) {
	t.Helper()
	var status, name string
	var advice bool
	err := h.a.pool.QueryRow(context.Background(), `SELECT status,detail->>'subscription',
        detail ? 'manual_sql' OR detail ? 'approval_required' FROM sage.findings
        WHERE category=$1 AND object_identifier=$2`, f.Category, f.ObjectIdentifier).
		Scan(&status, &name, &advice)
	if err != nil || status != "suppressed" || name != expectedName || advice {
		t.Errorf("state=%q subscription=%q old advice=%v error=%v", status, name, advice, err)
	}
}

func checkSuppressedDeletion(t *testing.T, h *signalHistory) {
	old := h.open(t, signalCritical(t, 20))
	suppressFinding(t, h.a.pool, old.Category, old.ObjectIdentifier)
	if got := h.step(t); len(got) != 0 || h.d.count() != 1 {
		t.Fatalf("deletion repaged: %v %v", got, h.d.events)
	}
	assertRetiredAdvice(t, h, old, "orders")
}

// Equal counters after an explicit reset can still represent new failures.
func TestSignalLifecycleCounterEvidence(t *testing.T) {
	ex := &RuleExtras{}
	s := pg19Sub(t, 2, 3, 4)
	s.StatsReset = timePtr(subT0.Add(-time.Hour))
	if got := pg19SubFindings(ex, s); len(got) != 0 {
		t.Fatalf("baseline: %+v", got)
	}
	s.StatsReset = timePtr(subT0)
	got := pg19SubFindings(ex, s)
	if len(got) != 1 {
		t.Fatalf("missing reset: %+v", got)
	}
	d := got[0].Detail
	if d["stats_reset"] != subT0.Format(time.RFC3339Nano) || d["counters_reset"] != true ||
		d["apply_error_count_delta"] != int64(2) || d["sync_table_error_count_delta"] != int64(3) ||
		d["sync_seq_error_count_delta"] != int64(4) || d["error_count_delta"] != int64(9) ||
		d["sync_error_count_delta"] != nil {
		t.Fatalf("missing measured reset or split deltas: %v", d)
	}
	s.ApplyErrorCount = i64(3)
	got = pg19SubFindings(ex, s)
	if len(got) != 1 || got[0].Detail["counters_reset"] == true ||
		got[0].Detail["apply_error_count_delta"] != int64(1) ||
		got[0].Detail["sync_table_error_count_delta"] != int64(0) ||
		got[0].Detail["sync_seq_error_count_delta"] != int64(0) {
		t.Fatalf("ordinary delta after reset: %+v", got)
	}
}

func TestSignalLifecycleLegacyCounterEvidence(t *testing.T) {
	ex := &RuleExtras{}
	s := liveSub("orders", 9)
	s.Enabled = false
	initial := pg19SubFindings(ex, s)
	if len(initial) != 1 || initial[0].Detail["apply_error_count_delta"] != nil ||
		initial[0].Detail["stats_reset"] != nil {
		t.Fatalf("unknown baseline invented comparison data: %+v", initial)
	}
	s.SyncErrorCount = i64(2)
	got := pg19SubFindings(ex, s)
	if len(got) != 1 || got[0].Detail["apply_error_count_delta"] != int64(0) ||
		got[0].Detail["sync_error_count_delta"] != int64(2) ||
		got[0].Detail["sync_seq_error_count_delta"] != nil ||
		got[0].Detail["sync_table_error_count_delta"] != nil {
		t.Fatalf("legacy delta must reflect measured counters: %+v", got)
	}
}
