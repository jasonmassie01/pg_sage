package analyzer

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/schema"
)

// Only the once-daily source result is supplied. Reuse the real analyzer,
// persistence, and routing path. TestDeferredSourceHistory exercises the
// monitor and the race between two processes on the same retained catalog.
type deferredUpgrade struct {
	observedUpgradeDetector
	source int
}

func (d *deferredUpgrade) DetectUpgrade(context.Context) (
	[]Finding, map[string][]string, int, error) {
	major := d.source
	d.source = 0
	return nil, nil, major, nil
}

func retainedUpgrade(t *testing.T) (*signalHistory, string, int) {
	t.Helper()
	h := newInventoryHistory(t)
	d := &deferredUpgrade{}
	id := d.target(19, true)
	if err := UpsertFindings(t.Context(), h.a.pool, d.findings); err != nil {
		t.Fatal(err)
	}
	err := h.a.pool.QueryRow(t.Context(),
		"SELECT current_setting('server_version_num')::int/10000").Scan(&d.source)
	if err != nil {
		t.Fatal(err)
	}
	d.findings, d.observed, d.evaluated = nil, nil, nil
	h.a.WithSupplementalDetector(d)
	return h, id, d.source
}

func deferredCycle(t *testing.T, h *signalHistory, tick int) error {
	t.Helper()
	v := stageInventory(t, h, tick)
	got := h.a.runSupplementalDetectors(t.Context())
	if len(got) != 0 {
		t.Fatalf("a deferred check cannot report a new verdict: %+v", got)
	}
	return h.a.finalizeCycle(t.Context(), v.all, h.a.eval.resolvable(v.all))
}

func TestDeferredUpgradeRetryWrite(t *testing.T) {
	h, id, live := retainedUpgrade(t)
	q := h.a.pool
	_, err := q.Exec(t.Context(), `ALTER TABLE sage.findings ADD CONSTRAINT reject_once
		CHECK (category <> 'upgrade_readiness' OR status <> 'resolved') NOT VALID`)
	if err != nil {
		t.Fatal(err)
	}
	err = deferredCycle(t, h, 1)
	if live > 14 && (err == nil || !strings.Contains(err.Error(), "reject_once")) {
		t.Fatalf("write rejection invisible: %v", err)
	}
	if live == 14 && err != nil {
		t.Fatalf("same-source attempt: %v", err)
	}
	if h.d.count() != 0 || countFindingRows(t, q, upgradeCategory, id, "open") != 1 {
		t.Fatal("failed retirement altered a row or sent an event")
	}
	_, err = q.Exec(t.Context(), "ALTER TABLE sage.findings DROP CONSTRAINT reject_once")
	if err != nil {
		t.Fatal(err)
	}
	verifyRetry(t, h, live, id)
}

func TestDeferredUpgradeRetryDispatch(t *testing.T) {
	h, id, live := retainedUpgrade(t)
	h.a.WithDispatcher(&noticeDown{})
	err := deferredCycle(t, h, 1)
	if live > 14 {
		if err == nil || !strings.Contains(err.Error(), "isolated route unavailable") {
			t.Errorf("dispatch refusal invisible: %v", err)
		}
		if countFindingRows(t, h.a.pool, upgradeCategory, id, "resolved") != 1 {
			t.Error("a refused route must leave the retired row visible")
		}
	} else if err != nil {
		t.Fatalf("unexpected same-source dispatch: %v", err)
	}
	if err := schema.Bootstrap(t.Context(), h.a.pool); err != nil {
		t.Fatalf("reopen prior history: %v", err)
	}
	other := inventoryWriter(h.a.pool, 2000)
	verifyRetry(t, other, live, id)
}

func verifyRetry(t *testing.T, h *signalHistory, live int, id string) {
	t.Helper()
	for _, tick := range []int{2, 3} {
		if err := deferredCycle(t, h, tick); err != nil {
			t.Fatalf("retry cycle %d: %v", tick, err)
		}
	}
	checkNoticeCount(t, h, 0)
	if live == 14 {
		if h.d.count() != 0 || countFindingRows(t, h.a.pool, upgradeCategory, id, "open") != 1 {
			t.Fatal("same-source blocker was closed without a fresh check")
		}
		return
	}
	if h.d.count() != 1 || countFindingRows(t, h.a.pool, upgradeCategory, id, "resolved") != 1 {
		t.Fatalf("expected one closed row and one alert on retry, events=%+v", h.d.events)
	}
	e := h.d.events[0]
	if !e.Resolve || e.Data["object"] != id || e.Data["resolution"] != "identity_retired" ||
		!strings.Contains(e.Body, "Recovery remains unverified.") {
		t.Fatalf("retry reported an unobserved recovery: %+v", e)
	}
}
