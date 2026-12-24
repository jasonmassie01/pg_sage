//go:build e2e

package e2e

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const readyAPI = `{"status":"ready","checks":{"config":"ok","control_db":"ok","schema":"ok"}}`

func TestStartupWaitsForReadinessAndCompleteBanner(t *testing.T) {
	password := randomHex(t)
	env := &testEnv{stderr: &syncBuffer{}}
	_, _ = io.WriteString(env.stderr, "[api] listening\n*** INITIAL ADMIN PASSWORD: ")
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/ready" {
			t.Errorf("unexpected readiness request %s %s", req.Method, req.URL.Path)
		}
		switch attempts.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case 2:
			_, _ = io.WriteString(env.stderr, password[:8])
		case 3:
			_, _ = io.WriteString(env.stderr, password[8:]+" ***\r\n")
		}
		_, _ = io.WriteString(w, readyAPI)
	}))
	defer server.Close()
	env.apiBase = server.URL
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := waitForBootstrap(ctx, env, "", time.Millisecond)
	if err != nil || got != password || attempts.Load() != 3 {
		t.Fatalf("expected both readiness and a complete banner, attempts=%d err=%v",
			attempts.Load(), err)
	}
}

func TestStartupPollRejectsFalseReadiness(t *testing.T) {
	private := randomHex(t)
	tests := []struct {
		name string
		code int
		body string
		want string
	}{
		{"not ready", 503, private, "HTTP 503"},
		{"redirect", 302, private, "HTTP 302"},
		{"empty", 200, "", "malformed"},
		{"malformed", 200, private, "malformed"},
		{"starting", 200, `{"status":"starting"}`, "incomplete"},
		{"missing checks", 200, `{"status":"ready"}`, "incomplete"},
		{"ready", 200, readyAPI, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ready" {
					t.Error("followed redirect")
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			got := readinessProblem(t.Context(), server.URL)
			if strings.Contains(got, private) || !strings.Contains(got, tc.want) ||
				(tc.want == "" && got != "") {
				t.Error("readiness result must describe the problem without exposing body data")
			}
		})
	}
}

func TestStartupExistingAdminAndMissingBanner(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, readyAPI)
	}))
	defer server.Close()
	env := &testEnv{apiBase: server.URL, stderr: &syncBuffer{}}
	password := randomHex(t)
	got, err := waitForBootstrap(t.Context(), env, password, time.Second)
	if err != nil || got != password {
		t.Fatal("existing administrator should use the supplied password")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	got, err = waitForBootstrap(ctx, env, "", time.Second)
	if got != "" || !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "missing admin password") {
		t.Fatalf("missing administrator must have a distinct timeout, got %v", err)
	}
}
