//go:build wired

// Package wired treats the release binary as a black box.
package wired

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestMain(m *testing.M) {
	for _, name := range []string{"WIRED_BIN", "SAGE_TEST_DATABASE_URL"} {
		if os.Getenv(name) == "" {
			fmt.Fprintln(os.Stderr, "missing", name)
			os.Exit(1)
		}
	}
	os.Exit(testdb.Run(m.Run, "wired"))
}

type sage struct {
	t                       *testing.T
	url, dir, dsn, password string
	client                  *http.Client
	cmd                     *exec.Cmd
}

func startSage(t *testing.T, dsn string) *sage {
	t.Helper()
	dir := t.TempDir()
	addr, release := endpoints(t)
	defer release()
	body := fmt.Sprintf("api:\n  listen_addr: %s\nprometheus:\n  listen_addr: %s\n", addr[0], addr[1])
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	s := &sage{t: t, url: "http://" + addr[0], dir: dir, dsn: dsn, password: rand.Text() + "!5aA"}
	release()
	t.Cleanup(s.halt)
	s.start()
	return s
}

func endpoints(t *testing.T) ([2]string, func()) {
	t.Helper()
	var list []net.Listener
	var addrs [2]string
	release := func() {
		for _, l := range list {
			if err := l.Close(); err != nil {
				t.Error(err)
			}
		}
		list = nil
	}
	for i := range addrs {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			release()
			t.Fatal(err)
		}
		list = append(list, l)
		addrs[i] = l.Addr().String()
	}
	return addrs, release
}

func (s *sage) start() {
	t := s.t
	t.Helper()
	bin, err := filepath.Abs(os.Getenv("WIRED_BIN"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	cmd.Dir = s.dir
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(name) {
		case "SYSTEMROOT", "WINDIR", "PATH", "TEMP", "TMP", "TMPDIR", "LANG", "COMSPEC":
			cmd.Env = append(cmd.Env, pair)
		}
	}
	const email = "shop@example.invalid"
	cmd.Env = append(cmd.Env, "SAGE_DATABASE_URL="+s.dsn, "SAGE_DATA_DIR="+s.dir,
		"HOME="+s.dir, "USERPROFILE="+s.dir, "SAGE_BOOTSTRAP_ADMIN_EMAIL="+email,
		"SAGE_BOOTSTRAP_ADMIN_PASSWORD="+s.password)
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s.cmd = cmd
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.client = &http.Client{Timeout: 15 * time.Second, Jar: jar}
	// The listener is live while the first boot is still preparing its tables.
	// Wait for the real API before checking access, including after a crash.
	s.until("a migrated database and a ready API", time.Minute, func() bool {
		return s.call("GET", "/ready", nil, nil) == 200
	})
	if got := s.call("GET", "/health", nil, nil); got != 200 {
		t.Fatalf("health after startup: %d", got)
	}
	if got := s.call("GET", "/api/v1/approvals", nil, nil); got != 401 {
		t.Fatalf("public approvals: %d", got)
	}
	login := map[string]string{"email": email, "password": s.password}
	if got := s.call("POST", "/api/v1/auth/login", login, nil); got != 200 {
		t.Fatalf("login: %d", got)
	}
}

func (s *sage) halt() {
	if s.cmd == nil {
		return
	}
	if s.client != nil {
		s.client.CloseIdleConnections()
	}
	if err := s.cmd.Process.Kill(); err != nil {
		s.t.Errorf("binary already exited: %v", err)
	}
	_ = s.cmd.Wait() // A deliberate hard stop returns a non-zero exit.
	s.cmd = nil
}
func (s *sage) until(what string, limit time.Duration, ok func() bool) {
	s.t.Helper()
	end := time.Now().Add(limit)
	for time.Now().Before(end) {
		if ok() {
			return
		}
		select {
		case <-s.t.Context().Done():
			s.t.Fatal("cancelled")
		case <-time.After(time.Second):
		}
	}
	s.t.Fatalf("not within %s: %s", limit, what)
}
func (s *sage) call(method, path string, in, out any, tag ...string) int {
	s.t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		s.t.Fatal(err)
	}
	if in == nil {
		data = nil
	}
	r, err := http.NewRequestWithContext(s.t.Context(), method, s.url+path, bytes.NewReader(data))
	if err != nil {
		s.t.Fatal(err)
	}
	r.Header.Set("Origin", s.url)
	r.Header.Set("Content-Type", "application/json")
	if len(tag) > 0 {
		r.Header.Set("If-Match", `"`+tag[0]+`"`)
		r.Header.Set("X-Sage-Surface", "history")
	}
	res, err := s.client.Do(r)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	if out != nil && res.StatusCode/100 == 2 {
		if err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out); err != nil {
			s.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return res.StatusCode
}
