package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEarlyListenerRejectsEveryWriteUntilReady(t *testing.T) {
	var h startingHandler
	for _, tc := range []struct {
		method, path string
		code         int
		text         string
	}{
		{"GET", "/health", 200, `"status":"ok"`},
		{"GET", "/ready", 503, `"control_db":"starting"`},
		{"GET", "/", 503, "pg_sage is starting"},
		{"POST", "/api/v1/auth/login", 503, `"code":"starting"`},
		{"DELETE", "/api/v1/actions/1", 503, `"code":"starting"`},
		{"PUT", "/health", 503, `"code":"starting"`},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.text) ||
			w.Header().Get("Cache-Control") != "no-store" ||
			tc.code == 503 && w.Header().Get("Retry-After") != "2" {
			t.Fatalf("%v: %d %v %s", tc, w.Code, w.Header(), w.Body.String())
		}
	}
	h.preparing.Store(true)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(w.Body.String(), "prepar") {
		t.Fatal("no preparing phase")
	}
}

func TestEarlyListenerHandoff(t *testing.T) {
	var h startingHandler
	s := httptest.NewServer(&h)
	defer s.Close()
	check := func(ready bool) {
		r, err := s.Client().Get(s.URL)
		if err != nil {
			t.Error(err)
			return
		}
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil || !(r.StatusCode == 200 && string(body) == "dashboard" ||
			!ready && r.StatusCode == 503 && strings.Contains(string(body), "starting")) {
			t.Errorf("handoff: status=%d %v", r.StatusCode, err)
		}
	}
	var group sync.WaitGroup
	for i := 0; i < 20; i++ {
		group.Go(func() { check(false) })
	}
	h.publish(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "dashboard")
	}))
	group.Wait()
	check(true)
}

func TestStartupTakenPortFailsBeforeDatabase(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	child := startMainChild(t, nil, "run", "--api-addr", l.Addr().String(),
		"--pg-url", "postgres://127.0.0.1:1/no")
	code := child.wait(t, 10*time.Second)
	out := child.out.String()
	if code != 1 || !strings.Contains(out, "already in use") ||
		!strings.Contains(out, "SAGE_API_ADDR") || strings.Contains(out, "listening on") ||
		strings.Contains(out, "connect to PostgreSQL") {
		t.Fatalf("port collision: %d %s", code, redactAdminPassword(out))
	}
}

func TestStartupDispatchBeforeConfig(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
		word string
	}{
		{[]string{"doctr", "--pg-url", "ignored"}, 64, "help"},
		{[]string{"start", "--config", "none.yaml"}, 64, "help"},
		{[]string{"--pg-url", "ignored", "prod"}, 64, "argument"},
		{[]string{"help"}, 0, "healthcheck"}, {[]string{"--help"}, 0, "run"},
		{[]string{"version"}, 0, "pg_sage"},
	} {
		child := startMainChild(t, nil, tc.args...)
		code := child.wait(t, 15*time.Second)
		out := child.out.String()
		if code != tc.code || !strings.Contains(out, tc.word) ||
			strings.Contains(out, "listening on") || strings.Contains(out, "ignored") {
			t.Fatalf("%s: exit=%d output=%s", tc.args[0], code, redactAdminPassword(out))
		}
	}
}

func TestHealthcheckFollowsAPIEnvironment(t *testing.T) {
	t.Setenv("SAGE_CONFIG_PATH", "absent.yml")
	t.Setenv("SAGE_API_ADDR", "127.0.0.1:9191")
	addr, source, err := healthcheckListenAddr("")
	if err != nil || addr != "127.0.0.1:9191" || source != "SAGE_API_ADDR" {
		t.Fatalf("env: %q %q %v", addr, source, err)
	}
	if a, src, err := healthcheckListenAddr(":90"); err != nil || a != ":90" || src != "--addr" {
		t.Fatalf("flag: %q %q %v", a, src, err)
	}
}
