package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestBusyChangeLeavesApprovalPending(t *testing.T) {
	fx := newCardFixture(t)
	_, release, err := fx.exec.ReserveStart(context.Background(), fx.sql)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	h := fx.router(t, testAdminUser())
	path := fmt.Sprintf("/api/v1/actions/%d/approve?database=orders", fx.queueID)
	start := time.Now()
	code, got := cardCall(t, h, http.MethodPost, path, map[string]any{})
	if code != http.StatusServiceUnavailable || got["code"] != "other_change" ||
		time.Since(start) > 7*time.Second {
		t.Fatalf("busy after %v: %d %v", time.Since(start), code, got)
	}
	if s, r := fx.status(t); s != "pending" || r != "" || fx.executions(t) != 0 {
		t.Fatalf("approval consumed: %q (%q)", s, r)
	}
	release()
	code, got = cardCall(t, h, http.MethodPost, path, map[string]any{})
	if code != http.StatusOK || fx.executions(t) != 1 {
		t.Fatalf("released: %d %v", code, got)
	}
}
