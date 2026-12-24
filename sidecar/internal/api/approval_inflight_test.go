package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/store"
)

func TestApprovalInflightText(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		start  *time.Time
		phrase string
	}{{&now, "started"}, {nil, "awaiting execution"}} {
		body := changeProgressBody(73, store.ChangeProgress{Status: "approved", Started: tc.start})
		for _, text := range []string{
			approvalOutcomeText("orders", body),
			cardApprovalText("operator", "Analyze", "orders", body),
		} {
			if !strings.Contains(text, "#73 on orders") || !strings.Contains(text, tc.phrase) ||
				!strings.Contains(text, "Changes") {
				t.Errorf("missing progress or lookup details in %q", text)
			}
			for _, wrong := range []string{"did not run", " ran ", "verified", "<nil>"} {
				if strings.Contains(text, wrong) {
					t.Errorf("misleading outcome in %q", text)
				}
			}
		}
	}
}

func TestApprovalInflightBulkDefaults(t *testing.T) {
	item := bulkApproveItem{ID: 5, Database: "orders"}
	for _, status := range []any{nil, "", 0, false, "failed"} {
		result := bulkOutcome(item, map[string]any{"status": status, "error": "refused"})
		if result.Status != "failed" || result.Executed || result.Code != "execution_failed" ||
			result.Reason != "refused" {
			t.Errorf("bad status %v gave %+v", status, result)
		}
	}
	missing := bulkOutcome(item, nil)
	if missing.Status != "failed" || missing.Executed || missing.Code != "execution_failed" {
		t.Errorf("empty receipt %+v", missing)
	}
}

// Cancel exactly when PostgreSQL is waiting to record the approved operation.
// The response must precede settlement, then the detached worker must finish once.
func cancelWhileRecording(t *testing.T, f *cardFixture, h http.Handler, path string,
	payload map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err = tx.Exec(t.Context(), "LOCK TABLE sage.action_log IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	var code int
	var body map[string]any
	done := make(chan struct{})
	go func() {
		defer close(done)
		code, body = serveJSON(h, req)
	}()
	waitForBlockedWriter(t, f)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("request still waiting for the final record after cancellation")
	}
	if s, _ := f.status(t); s != "approved" || f.executions(t) != 0 {
		t.Fatalf("before release: %s, executions %d", s, f.executions(t))
	}
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	awaitChange(t, f)
	return code, body
}

func TestApprovalInflightBulkCancellation(t *testing.T) {
	f := newCardFixture(t)
	other := f.addItem(t, "safe")
	items := f.bulkBody(t, bulkItem{f.queueID, f.sql}, other)
	code, body := cancelWhileRecording(t, f, f.router(t, operatorUser()), bulkApprovePath,
		map[string]any{"items": items})
	rows := bulkResults(t, body)
	if code != 200 || len(rows) != 2 || body["failed"] != float64(0) ||
		body["approved"] != float64(0) || body["executing"] != float64(1) ||
		body["refused"] != float64(1) {
		t.Fatalf("bulk response %d %v", code, body)
	}
	if rows[0]["status"] != "executing" || rows[0]["execution_started"] != true ||
		rows[0]["executed"] != false || rows[0]["id"] != float64(f.queueID) ||
		rows[0]["database"] != "orders" || rows[0]["code"] != nil {
		t.Fatalf("lost the accepted change: %v", rows[0])
	}
	if rows[1]["status"] != "refused" || rows[1]["code"] != "cancelled" ||
		f.statusOf(t, other.id) != "pending" || f.runsOf(t, other.sql) != 0 {
		t.Fatalf("unstarted item: %v", rows[1])
	}
}

func TestApprovalInflightAllowCancellation(t *testing.T) {
	f := newAllowFixture(t, 9)
	h := f.routerAs(testAdminUser(), nil)
	body := map[string]any{"card_hash": f.hashOf(t, h, f.queueID)}
	code, got := cancelWhileRecording(t, f.cardFixture, h, allowPath(f.queueID), body)
	if code != 202 || got["execution_started"] != true || got["status"] != "executing" ||
		got["queue_id"] != float64(f.queueID) || got["database"] != "orders" ||
		got["allow_always"] != false || got["autonomy_code"] != "execution_pending" {
		t.Fatalf("unsettled change %d %v", code, got)
	}
	if f.level(t) != earned.L2 || f.promotionsToL3(t) != 0 {
		t.Fatal("an unfinished change granted unattended execution")
	}
}

func TestApprovalInflightNoID(t *testing.T) {
	body := map[string]any{"status": "executing", "ok": true}
	got := approvalOutcomeText("orders", body)
	if got != "Change on orders started. Check Changes for the result." {
		t.Fatalf("receipt without a number: %q", got)
	}
}
