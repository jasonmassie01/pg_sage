//go:build !windows

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// The test harness owns the same PID before and after exec. Windows waits
// for a child in the same console and needs separate lifecycle coverage.
func TestMainRestartsWithoutSupervisor(t *testing.T) {
	dsn := testdb.CreateDatabase(t, "restart_self")
	api, prom := listenAddrs(t)
	path := writeChildConfig(t, fmt.Sprintf(`mode: standalone
postgres:
  database_url: %q
api:
  listen_addr: %q
prometheus:
  listen_addr: %q
llm:
  enabled: false
`, dsn, api, prom))
	child := startMainChild(t, nil, "--config", path)
	child.waitForOutput(t, childStartTimeout, "[prometheus] listening on "+prom)
	waitForListeners(t, 10*time.Second, api, prom)
	cookie := adminSession(t, child, api, adminPasswordFrom(t, child.out.String()))
	if code := postRestart(t, api, cookie); code != 200 {
		t.Fatalf("restart = %d", code)
	}
	child.waitForOutput(t, 30*time.Second, "[shutdown] restarting pg_sage")
	deadline := time.Now().Add(childStartTimeout)
	for strings.Count(child.out.String(), "[prometheus] listening on "+prom) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("same process never resumed serving")
		}
		select {
		case <-child.done:
			t.Fatalf("process exited before serving again, exit %d", child.wait(t, time.Second))
		case <-time.After(100 * time.Millisecond):
		}
	}
	waitForListeners(t, 10*time.Second, api, prom)
	assertServing(t, api, prom, "standalone")
	if code := child.terminate(t); code != 0 {
		t.Fatalf("stop after replacement = %d", code)
	}
}
