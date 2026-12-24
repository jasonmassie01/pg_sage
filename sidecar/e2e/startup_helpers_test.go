//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// Listening only proves the startup page is live. The database migration,
// first administrator and sign-in routes still have to become available.
func waitReady(t *testing.T, env *testEnv) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), startupTimeout)
	defer cancel()
	password, err := waitForBootstrap(ctx, env, os.Getenv("SAGE_E2E_ADMIN_PASSWORD"), pollInterval)
	if err != nil {
		t.Fatalf("startup within %s: %v", startupTimeout, err)
	}
	login(t, env, password)
}

func waitForBootstrap(
	ctx context.Context, env *testEnv, existing string, interval time.Duration,
) (string, error) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		problem := readinessProblem(ctx, env.apiBase)
		if problem == "" {
			if password := parseAdminPassword(env.stderr.String()); password != "" {
				return password, nil
			}
			if existing != "" {
				return existing, nil
			}
			problem = "API ready but missing admin password (existing admin needs SAGE_E2E_ADMIN_PASSWORD)"
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("%s: %w", problem, ctx.Err())
		case <-tick.C:
		}
	}
}

func bootstrapClient() *http.Client {
	return &http.Client{
		Timeout: requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Keep diagnostic text bounded and free of arbitrary response or log data.
func readinessProblem(ctx context.Context, apiBase string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/ready", nil)
	if err != nil {
		return "invalid API address"
	}
	resp, err := bootstrapClient().Do(req)
	if err != nil {
		return "cannot connect to /ready"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("/ready HTTP %d", resp.StatusCode)
	}
	var state struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil || json.Unmarshal(body, &state) != nil {
		return "malformed /ready response"
	}
	if state.Status != "ready" || state.Checks["config"] != "ok" ||
		state.Checks["control_db"] != "ok" || state.Checks["schema"] != "ok" {
		return "incomplete /ready checks"
	}
	return ""
}

func login(t *testing.T, env *testEnv, password string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"email":    "admin@pg-sage.local",
		"password": password,
	})
	if err != nil {
		t.Fatal("could not encode login")
	}
	resp, err := bootstrapClient().Post(
		env.apiBase+"/api/v1/auth/login", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatal("login POST failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: status %d", resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == "sage_session" && c.Value != "" {
			env.sessionCookie = c
			clearForcedPasswordChange(t, env, password, resp.Body)
			t.Log("authenticated as bootstrap admin")
			return
		}
	}
	t.Fatal("login succeeded but no sage_session cookie set")
}

// Read only a complete banner. The subprocess can split writes between polls.
func parseAdminPassword(stderr string) string {
	const marker = "*** INITIAL ADMIN PASSWORD: "
	for _, line := range strings.Split(stderr, "\n") {
		password, ok := strings.CutPrefix(strings.TrimSpace(line), marker)
		if ok {
			if value, complete := strings.CutSuffix(password, " ***"); complete {
				return value
			}
		}
	}
	return ""
}
