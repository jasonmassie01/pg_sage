package analyzer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Snapshots arrive serially. Exercise the actual snapshot field names on deserialization.
func signalSub(t *testing.T, name string, oid uint32, errors int64) collector.SubscriptionInfo {
	t.Helper()
	s := liveSub(name, errors)
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"oid":%d}`, oid)), &s); err != nil {
		t.Fatalf("subscription identity: %v", err)
	}
	return s
}

func TestSignalPG19SubscriptionRenameWithReusedName(t *testing.T) {
	for _, delta := range []int64{0, 1} {
		ex := &RuleExtras{}
		a := signalSub(t, "a", 10, 0)
		b := signalSub(t, "b", 20, 9)
		prev := subSnap(subT0.Add(-time.Minute), a, b)
		if got := ruleSubscriptionErrors(prev, nil, phase2Config(), ex); len(got) != 0 {
			t.Fatalf("historical counters produced %+v", got)
		}
		cur := subSnap(subT0, signalSub(t, "a", 20, 9), signalSub(t, "c", 10, delta))
		got := ruleSubscriptionErrors(cur, prev, phase2Config(), ex)
		if len(got) != int(delta) || (delta == 1 &&
			(got[0].ObjectIdentifier != "subscription:c" || got[0].Detail["error_count_delta"] != delta)) {
			t.Errorf("delta %d for OID 10 produced %+v, historical OID 20 must stay quiet", delta, got)
		}
	}
}

func TestSignalPG19NoWorkerIdentity(t *testing.T) {
	absent := func(name string, oid uint32) collector.SubscriptionInfo {
		s := signalSub(t, name, oid, 0)
		s.WorkerPID, s.LatestEndTime = nil, nil
		return s
	}
	prev := subSnap(subT0.Add(-time.Minute), absent("a", 10))
	cur := subSnap(subT0, absent("a", 11), absent("c", 10))
	got := lagFindings(cur, prev, phase2Config())
	if len(got) != 1 || got[0].ObjectIdentifier != "subscription:c" ||
		got[0].Detail["worker_running"] != false {
		t.Fatalf("worker absence = %+v, want two missing readings only for OID 10", got)
	}
}

func TestSignalPG19SubscriptionRecentReceipt(t *testing.T) {
	older, newer := "0/FF", "0/100"
	s := liveSub("orders", 0)
	s.LatestEndTime = timePtr(subT0.Add(-6 * time.Minute))
	s.ReceivedLSN = &older
	prev := subSnap(subT0.Add(-time.Minute), s)
	s.ReceivedLSN = &newer
	s.LastMsgReceiptTime = timePtr(subT0.Add(-time.Second))
	if got := lagFindings(subSnap(subT0, s), prev, phase2Config()); len(got) != 0 {
		t.Errorf("recent messages, skewed publisher clock: %+v", got)
	}
	s.LastMsgReceiptTime = nil
	if got := lagFindings(subSnap(subT0, s), prev, phase2Config()); len(got) != 0 {
		t.Errorf("recent WAL progress without receipt clock: %+v", got)
	}
}

func TestSignalPG19SubscriptionAgeEvidence(t *testing.T) {
	for _, source := range []string{"last_msg_receipt_time", "latest_end_time"} {
		s := liveSub("orders", 0)
		stale := timePtr(subT0.Add(-6 * time.Minute))
		if source == "last_msg_receipt_time" {
			s.LastMsgReceiptTime = stale
		} else {
			s.LatestEndTime = stale
		}
		got := lagFindings(subSnap(subT0, s), nil, phase2Config())
		if len(got) != 1 || got[0].Detail["lag_seconds"] != float64(360) ||
			got[0].Detail["lag_source"] != source {
			t.Errorf("stale %s: want measured age and source, got %+v", source, got)
			continue
		}
		if strings.Contains(got[0].Title, "reported to its publisher") ||
			strings.Contains(got[0].Recommendation, "has not confirmed WAL") {
			t.Errorf("%s cannot prove missing acknowledgements: %+v", source, got)
		}
	}
}

func TestSignalPG19SubscriptionFutureClock(t *testing.T) {
	s := liveSub("orders", 0)
	s.LatestEndTime = timePtr(subT0.Add(time.Hour))
	a := slotHoldAnalyzer(&slotTestClock{now: subT0})
	ok, kept, n := subCycle(a, subSnap(subT0, s), nil, "subscription_lag")
	if n != 0 || (ok && (len(kept) != 1 || kept[0] != "subscription:orders")) {
		t.Fatalf("future clock: resolvable=%v kept=%v n=%d, want held", ok, kept, n)
	}
}
