package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/change"
)

func changeURL(f *cardFixture) string {
	return fmt.Sprintf("/api/v1/changes/%d?database=orders", f.queueID)
}

func startURL(f *cardFixture) string {
	return fmt.Sprintf("/api/v1/approvals/%d/approve?database=orders", f.queueID)
}

// Hold SHARE UPDATE EXCLUSIVE against the actual table. The request must end
// while the ANALYZE is waiting. Only the worker may keep the reservation.
func TestChangeProgressAfterTabCloses(t *testing.T) {
	f := newCardFixture(t)
	h := f.router(t, operatorUser())
	hash := f.cardHash(t)
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	table := pgx.Identifier{"public", f.table}.Sanitize()
	if _, err = tx.Exec(t.Context(),
		"LOCK TABLE "+table+" IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	code, b := cardCall(t, h, http.MethodPost, startURL(f), map[string]any{"card_hash": hash})
	if code != 202 || b["label"] != "Working" || b["execution_started"] != true ||
		b["executed"] == true || time.Since(before) >= 2*time.Second {
		t.Fatalf("blocked approval %d %v after %v", code, b, time.Since(before))
	}
	code, b = cardCall(t, h, http.MethodGet, changeURL(f), nil)
	if code != 200 || b["status"] != "executing" || b["started_at"] == nil ||
		b["finished_at"] != nil || b["database"] != "orders" || b["title"] == "" {
		t.Fatalf("progress: %d %v", code, b)
	}
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	awaitChange(t, f)
	code, b = cardCall(t, h, http.MethodPost, startURL(f), map[string]any{"card_hash": hash})
	if code != 409 || f.executions(t) != 1 {
		t.Fatalf("repeat %d %v", code, b)
	}
}

func awaitChange(t *testing.T, f *cardFixture) {
	t.Helper()
	h := f.router(t, operatorUser())
	for end := time.Now().Add(10 * time.Second); ; {
		code, b := cardCall(t, h, http.MethodGet, changeURL(f), nil)
		if code == 200 && b["status"] == "executed" && b["executed"] == true &&
			b["run_state"] == "done" && b["finished_at"] != nil && f.executions(t) == 1 {
			checkReceiptResult(t, f, b)
			return
		}
		if time.Now().After(end) {
			t.Fatalf("after unlocking %d %v", code, b)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// ANALYZE can finish without measurable impact. A build can be done while
// its verification is still running. Match the actual recorded outcome.
func checkReceiptResult(t *testing.T, f *cardFixture, b map[string]any) {
	t.Helper()
	var outcome, verdict, verification string
	var id int64
	err := f.pool.QueryRow(t.Context(), `SELECT a.id,a.outcome,COALESCE(o.verdict,''),q.verification_status
 FROM sage.action_queue q JOIN sage.action_log a ON a.id=q.action_log_id
 LEFT JOIN sage.action_outcome o ON o.action_log_id=a.id
 WHERE q.id=$1 AND a.sql_executed=$2 AND NOT q.holds_change_slot`, f.queueID, f.sql).
		Scan(&id, &outcome, &verdict, &verification)
	want := change.FromAction(outcome, verdict)
	// The outcome and queue verification are separate commits. Either may
	// advance between GET and SELECT. No other transition is valid here.
	checking := change.FromAction("monitoring", "")
	advanced := b["result_state"] == checking.Result || b["verification_status"] != verification
	if err == nil && want.Final && advanced {
		b = laterReceipt(t, f, b, id, want)
		// The verifier may commit between the SELECT and that second GET.
		// Only a pending verification may advance, on this exact action.
		if (verification == "pending" || verification == "monitoring") &&
			b["verification_status"] != verification {
			err = f.pool.QueryRow(t.Context(), `SELECT verification_status FROM sage.action_queue
 WHERE id=$1 AND action_log_id=$2 AND NOT holds_change_slot`, f.queueID, id).Scan(&verification)
			if err == nil && verification != "inconclusive" && verification != "verified" {
				t.Fatalf("unexpected verification transition to %q", verification)
			}
		}
	}
	if err != nil || id <= 0 || b["action_log_id"] != float64(id) || want.Run != "done" ||
		b["label"] != want.Label || b["result_state"] != want.Result || verification == "" ||
		b["verification_status"] != verification || b["database"] != "orders" ||
		b["queue_id"] != float64(f.queueID) {
		t.Fatalf("receipt disagrees with action %d %+v %q: %v %v", id, want, verification, b, err)
	}
}

func laterReceipt(t *testing.T, f *cardFixture, b map[string]any, id int64,
	want change.Info) map[string]any {
	t.Helper()
	before := change.FromAction("monitoring", "")
	same := b["result_state"] == want.Result && b["label"] == want.Label
	checking := b["result_state"] == before.Result && b["label"] == before.Label
	active := b["verification_status"] == "pending" || b["verification_status"] == "monitoring"
	if !active || (!checking && !same) || b["action_log_id"] != float64(id) ||
		b["database"] != "orders" || b["queue_id"] != float64(f.queueID) {
		t.Fatalf("invalid initial receipt: %v", b)
	}
	code, latest := cardCall(t, f.router(t, operatorUser()), "GET", changeURL(f), nil)
	if code != http.StatusOK || latest["executed"] != true || latest["status"] != "executed" ||
		latest["finished_at"] == nil || latest["queue_id"] != b["queue_id"] ||
		latest["database"] != b["database"] || f.executions(t) != 1 {
		t.Fatalf("after verification: %d %v", code, latest)
	}
	return latest
}

func TestChangeProgressScopeAndWait(t *testing.T) {
	f := newCardFixture(t)
	h := f.router(t, operatorUser())
	path := changeURL(f)
	if c, b := cardCall(t, h, "GET", path, nil); c != 200 || b["label"] != "Waiting for you" {
		t.Fatalf("pending %d %v", c, b)
	}
	for _, tc := range []struct {
		h    http.Handler
		url  string
		want int
	}{
		{h, "/api/v1/changes/0?database=orders", 400},
		{h, "/api/v1/changes/2147483647?database=orders", 404},
		{h, fmt.Sprintf("/api/v1/changes/%d?database=other", f.queueID), 404},
		{f.router(t, viewerUser()), path, 403},
	} {
		if c, b := cardCall(t, tc.h, "GET", tc.url, nil); c != tc.want {
			t.Fatalf("%s %d %v", tc.url, c, b)
		}
	}
	body := map[string]any{"card_hash": f.cardHash(t)}
	for _, v := range []string{"", "0", "-1", "abc", "26", "1&wait=3"} {
		if c, b := cardCall(t, h, "POST", startURL(f)+"&wait="+v, body); c != 400 {
			t.Fatalf("wait %q: %d %v", v, c, b)
		}
	}
	if status, _ := f.status(t); status != "pending" || f.executions(t) != 0 {
		t.Fatalf("invalid requests consumed approval: %q", status)
	}
	if c, b := cardCall(t, h, "POST", startURL(f)+"&wait=25", body); c != 200 ||
		b["executed"] != true {
		t.Fatalf("wait %d %v", c, b)
	}
	awaitChange(t, f)
}
