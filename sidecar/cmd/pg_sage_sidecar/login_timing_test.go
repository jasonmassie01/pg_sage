package main

import (
	"regexp"
	"testing"
	"time"
)

// Only extract numeric fields from the daemon's access log. A child can
// also print the bootstrap password, so never emit complete log lines.
var loginTiming = regexp.MustCompile(
	`api access method=POST status=([0-9]{3}) latency_ms=([0-9]+) pattern="POST /api/v1/auth/login"`)

func logChildLoginTiming(t *testing.T, child *mainChild, elapsed time.Duration) {
	t.Helper()
	// The client's original ten-second deadline has already been enforced.
	// On failure only, let the child finish writing its access log before
	// cleanup kills it. A late response cannot turn a failure into a pass.
	until := time.Now().Add(2 * time.Second)
	for {
		if fields := loginTiming.FindStringSubmatch(child.out.String()); fields != nil {
			t.Logf("initial login client_ms=%d server_ms=%s status=%s",
				elapsed.Milliseconds(), fields[2], fields[1])
			return
		}
		if !t.Failed() || time.Now().After(until) {
			t.Logf("initial login client_ms=%d no completed login access record",
				elapsed.Milliseconds())
			return
		}
		select {
		case <-child.done:
			t.Logf("initial login client_ms=%d child stopped before record",
				elapsed.Milliseconds())
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestChildLoginTimingSelectsOnlyPasswordPost(t *testing.T) {
	const prefix = "api access method=POST status=200 latency_ms=123 pattern="
	for _, input := range []string{"", prefix, prefix + `"POST /api/v1/auth/password"`,
		prefix + `"POST /api/v1/auth/login/next"`, `latency_ms=12 "POST /api/v1/auth/login"`} {
		if loginTiming.MatchString(input) {
			t.Error("accepted an incomplete or unrelated access event")
		}
	}
	line := prefix + `"POST /api/v1/auth/login" other=excluded`
	if m := loginTiming.FindStringSubmatch(line); len(m) != 3 || m[1] != "200" || m[2] != "123" {
		t.Fatal("login status and duration were not captured independently")
	}
}
