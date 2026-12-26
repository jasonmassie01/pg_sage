package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
)

// CHG-01: a change that may not start for a reason that passes answers 503
// with a code, and the question stays open.

func holdFixture(t *testing.T, code string) *cardFixture {
	t.Helper()
	fx := newCardFixture(t)
	fx.exec.WithEmergencyStopCheck(nil)
	fx.exec.WithFreeConnections(func(context.Context) (int, error) { return 100, nil })
	fx.exec.WithStopReader(func(context.Context) (executor.EmergencyStopState, error) {
		return executor.EmergencyStopState{}, nil
	})
	if code == "stop_unknown" {
		fx.exec.WithStopReader(func(context.Context) (executor.EmergencyStopState, error) {
			return executor.EmergencyStopState{}, errors.New("statement timeout")
		})
	} else {
		fx.exec.WithFreeConnections(func(context.Context) (int, error) { return 5, nil })
	}
	return fx
}

func TestAHeldStartAnswers503AndKeepsTheQuestion(t *testing.T) {
	for _, code := range []string{"stop_unknown", "connections"} {
		for _, route := range []string{"approvals", "actions"} {
			t.Run(code+"/"+route, func(t *testing.T) {
				fx := holdFixture(t, code)
				body := map[string]any{}
				if route == "approvals" {
					body["card_hash"] = fx.cardHash(t)
				}
				path := fmt.Sprintf("/api/v1/%s/%d/approve?database=orders", route, fx.queueID)
				h := fx.router(t, testAdminUser())
				status, got := cardCall(t, h, http.MethodPost, path, body)
				if status != http.StatusServiceUnavailable || got["code"] != code ||
					got["error"] == "" {
					t.Fatalf("answer = %d %v, want 503 %s", status, got, code)
				}
				if s, reason := fx.status(t); s != "pending" || reason != "" {
					t.Fatalf("the question is %q (%q), want it still open", s, reason)
				}
				if n := fx.executions(t); n != 0 {
					t.Fatalf("%d executions of a held change", n)
				}
				fx.exec.WithStopReader(func(context.Context) (executor.EmergencyStopState, error) {
					return executor.EmergencyStopState{}, nil
				})
				fx.exec.WithFreeConnections(func(context.Context) (int, error) { return 6, nil })
				status, got = cardCall(t, h, http.MethodPost, path, body)
				status, got = approvalReceipt(t, h, fx, status, got)
				if status != http.StatusOK || got["executed"] != true || fx.executions(t) != 1 {
					t.Fatalf("the same yes afterwards = %d %v, want it to run", status, got)
				}
			})
		}
	}
}

func TestAHeldStartOfExecuteAnswers503(t *testing.T) {
	for _, code := range []string{"stop_unknown", "connections"} {
		fx := holdFixture(t, code)
		status, got := cardCall(t, fx.router(t, testAdminUser()), http.MethodPost,
			"/api/v1/actions/execute", map[string]any{"finding_id": fx.findingID,
				"sql": fx.sql, "database": "orders"})
		if status != http.StatusServiceUnavailable || got["code"] != code {
			t.Errorf("%s: execute = %d %v, want 503 with the code", code, status, got)
		}
		if n := fx.executions(t); n != 0 {
			t.Errorf("%s: %d executions", code, n)
		}
	}
}

// A stop is lifted later. A yes pressed while it is on must not use up the
// question, and the answer names the stop, not "executor disabled".
func TestAYesDuringAStopKeepsTheQuestion(t *testing.T) {
	for _, route := range []string{"approvals", "actions"} {
		t.Run(route, func(t *testing.T) {
			fx := holdFixture(t, "stop")
			fx.exec.WithFreeConnections(func(context.Context) (int, error) { return 100, nil })
			on := true
			fx.exec.WithStopReader(func(context.Context) (executor.EmergencyStopState, error) {
				return executor.EmergencyStopState{Stopped: on}, nil
			})
			fx.exec.SetExecutorEnabled(false) // as the stop control does
			body := map[string]any{}
			if route == "approvals" {
				body["card_hash"] = fx.cardHash(t)
			}
			path := fmt.Sprintf("/api/v1/%s/%d/approve?database=orders", route, fx.queueID)
			h := fx.router(t, testAdminUser())
			status, got := cardCall(t, h, http.MethodPost, path, body)
			if status != http.StatusConflict || got["code"] != "emergency_stop" {
				t.Fatalf("answer = %d %v, want 409 emergency_stop", status, got)
			}
			if s, reason := fx.status(t); s != "pending" || reason != "" {
				t.Fatalf("the question is %q (%q), want it still open", s, reason)
			}
			if n := fx.executions(t); n != 0 {
				t.Fatalf("%d executions during a stop", n)
			}
			on = false
			fx.exec.SetExecutorEnabled(true)
			status, got = cardCall(t, h, http.MethodPost, path, body)
			status, got = approvalReceipt(t, h, fx, status, got)
			if status != http.StatusOK || got["executed"] != true || fx.executions(t) != 1 {
				t.Fatalf("the same yes after the stop = %d %v, want it to run", status, got)
			}
		})
	}
}
