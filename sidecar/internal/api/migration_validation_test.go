//go:build cgo

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/executor"
)

const checkInvoice = "ALTER TABLE acme.invoice VALIDATE CONSTRAINT total_due"

func invoiceRequest() map[string]string {
	return map[string]string{"database": "shop", "sql": checkInvoice, "proof": strings.Repeat("a", 64)}
}

// Only the executor call is doubled. TestMigrationValidation* in the executor
// and the full-surface observer exercise the real stored proposal.
func TestValidationRequestBound(t *testing.T) {
	var calls atomic.Int32
	h := validationHandler(func(ctx context.Context, db, sql, proof string, by int) (int, error) {
		_, hasDeadline := ctx.Deadline()
		if !hasDeadline || db != "shop" || sql != checkInvoice || by != 9 ||
			proof != invoiceRequest()["proof"] {
			t.Error("review and request differ or unbounded database work")
		}
		calls.Add(1)
		return 12, nil
	})
	for i := range 2 {
		t.Run(string(rune('a'+i)), func(t *testing.T) {
			t.Parallel()
			rec := postLint(t, h, &auth.User{ID: 9}, lintBody(t, invoiceRequest()))
			var receipt struct {
				Database string `json:"database"`
				QueueID  int    `json:"queue_id"`
			}
			err := json.Unmarshal(rec.Body.Bytes(), &receipt)
			if rec.Code != 201 || err != nil || receipt.Database != "shop" || receipt.QueueID != 12 {
				t.Fatalf("receipt=%+v status=%d err=%v", receipt, rec.Code, err)
			}
		})
	}
	t.Cleanup(func() {
		if calls.Load() != 2 {
			t.Errorf("wanted two independent calls, got %d", calls.Load())
		}
	})
}

func TestValidationRequestInvalid(t *testing.T) {
	h := validationHandler(func(context.Context, string, string, string, int) (int, error) {
		t.Error("submitted an invalid validation")
		return 0, nil
	})
	good := lintBody(t, invoiceRequest())
	inputs := []string{"", "null", "{}", good + "{}", good + " false",
		strings.Replace(good, `"shop"`, `4`, 1)}
	for _, invalid := range [][2]string{
		{"database", ""}, {"database", "all"}, {"database", "test@bad"},
		{"proof", ""}, {"proof", strings.Repeat("z", 64)}, {"proof", strings.Repeat("a", 63)},
		{"proof", strings.Repeat("a", 65)}, {"extra", "run"}, {"sql", " "},
		{"sql", "DROP TABLE test"}, {"sql", checkInvoice + "; SELECT 1"},
		{"sql", strings.Repeat(" ", 100001) + checkInvoice},
	} {
		req := invoiceRequest()
		req[invalid[0]] = invalid[1]
		inputs = append(inputs, lintBody(t, req))
	}
	for i, body := range inputs {
		rec := postLint(t, h, &auth.User{ID: 9}, body)
		if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "queue_id") {
			t.Errorf("invalid request %d returned %d", i, rec.Code)
		}
	}
}

func TestValidationRequestHeld(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{executor.ErrValidationChanged, 409}, {executor.ErrValidationUnavailable, 422},
		{context.DeadlineExceeded, 503}, {errors.New("fixture failure"), 503}, {nil, 503},
	} {
		h := validationHandler(func(context.Context, string, string, string, int) (int, error) {
			return 0, tc.err
		})
		rec := postLint(t, h, &auth.User{ID: 9}, lintBody(t, invoiceRequest()))
		body := rec.Body.String()
		if rec.Code != tc.status || body == "" || strings.Contains(body, "queue_id") ||
			strings.Contains(body, "fixture failure") {
			t.Errorf("wanted refusal %d, got %d %s", tc.status, rec.Code, body)
		}
	}
}
