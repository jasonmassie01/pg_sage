package api

import (
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
)

func TestRestartCancellationAndValidation(t *testing.T) {
	previous := restartDrain
	restartDrain = &executor.ChangeDrain{}
	defer func() { restartDrain = previous }()
	var fired atomic.Bool
	SetRestartFunc(func() { fired.Store(true) })
	defer SetRestartFunc(nil)
	leave, err := restartDrain.Enter("Build an index on orders")
	if err != nil {
		t.Fatal(err)
	}
	attempt := func(method, body string, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		restartHandler(w, httptest.NewRequest(method, "/api/v1/restart", strings.NewReader(body)))
		if w.Code != status || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s %s got %d %s", method, body, w.Code, w.Body.String())
		}
	}
	attempt("GET", "", 200, "Build an index on orders")
	for _, bad := range []string{`{"when":"no"}`, `{"bad":true}`, `{}{}`, "null", "[]"} {
		attempt("POST", bad, 400, "error")
	}
	attempt("POST", `{"when":"now"}`, 409, "error")
	attempt("POST", `{"when":"idle"}`, 200, "waiting")
	attempt("GET", "", 200, "waiting")
	attempt("DELETE", "", 200, "idle")
	leave()
	time.Sleep(600 * time.Millisecond)
	if fired.Load() || restartDrain.Status().Status != "idle" {
		t.Fatal("restart survived cancel")
	}
}
