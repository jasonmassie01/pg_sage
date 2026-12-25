package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const approvalWorking = `{"ok":true,"id":42,"queue_id":42,"database":"orders",` +
	`"status":"executing","execution_started":true,"label":"Working"}`
const approvalDone = `{"id":42,"queue_id":42,"database":"orders","status":"executed",` +
	`"executed":true,"action_log_id":807,"verification_status":"verified","label":"Done"}`

func approvalReplay(t *testing.T, accepted string, status int, final string) *replaySidecar {
	t.Helper()
	f := newReplay()
	f.on(t, "GET /api/v1/approvals/42", 200, "card_42.json")
	f.on(t, "POST /api/v1/approvals/42/approve", 202, accepted)
	f.on(t, "GET /api/v1/changes/42?database=orders", status, final)
	return f
}

func checkApprovalCount(t *testing.T, f *replaySidecar, polls int) {
	t.Helper()
	posts := f.requests(http.MethodPost)
	if len(posts) != 1 || posts[0].query != "database=orders&wait=1" ||
		posts[0].body["card_hash"] != card42Hash {
		t.Fatal("must submit exactly one reviewed approval with a one-second wait")
	}
	reads := f.requests(http.MethodGet)
	if len(reads) != polls+1 {
		t.Fatalf("after card expected %d status checks, got %d", polls, len(reads)-1)
	}
	for _, r := range reads[1:] {
		if r.path != "/api/v1/changes/42" || r.query != "database=orders" {
			t.Fatalf("status read lost the reviewed identity: %s?%s", r.path, r.query)
		}
	}
}

func TestCLIApprove_TracksAcceptedChange(t *testing.T) {
	f := approvalReplay(t, approvalWorking, 200, approvalWorking)
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/changes/42" && polls.Add(1) == 2 {
			f.on(t, "GET /api/v1/changes/42?database=orders", 200, approvalDone)
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	code, out, errOut := runCLIAt(t, srv.URL, "", "approve", "42", "--yes")
	if code != 0 || !strings.Contains(out, "Working") || !strings.Contains(out, "verified") ||
		!strings.Contains(out, "807") || strings.Contains(out, "failed") || errOut != "" {
		t.Fatalf("expected progress and the final verified action log, exit %d", code)
	}
	checkApprovalCount(t, f, 2)
}

func TestCLIApprove_OneFinalJSON(t *testing.T) {
	for _, tc := range []struct {
		status string
		exit   int
	}{
		{"executed", 0}, {"failed", 1}, {"indeterminate", 1}, {"executed_but_unrecorded", 1},
	} {
		t.Run(tc.status, func(t *testing.T) {
			final := fmt.Sprintf(`{"id":42,"queue_id":42,"database":"orders","status":%q,`+
				`"executed":%t,"action_log_id":807}`, tc.status, tc.status == "executed")
			f := approvalReplay(t, approvalWorking, 200, final)
			srv := httptest.NewServer(f)
			defer srv.Close()
			code, out, errOut := runCLIAt(t, srv.URL, "", "approve", "42", "--yes", "--json")
			result := assertOneJSONDocument(t, "approve", out)
			if code != tc.exit || result["status"] != tc.status || result["action_log_id"] != float64(807) ||
				!strings.Contains(errOut, "Working") {
				t.Fatalf("expected final %s JSON with exit %d, got exit %d", tc.status, tc.exit, code)
			}
			checkApprovalCount(t, f, 1)
		})
	}
}

func TestCLIApprove_UnconfirmedIsNotARetry(t *testing.T) {
	for _, tc := range []struct {
		name, accepted, final string
		status, polls, exit   int
	}{
		{"empty", "{}", approvalDone, 200, 0, 1},
		{"wrong acceptance", strings.Replace(approvalWorking, "orders", "inventory", 1),
			approvalDone, 200, 0, 1},
		{"wrong database", approvalWorking,
			strings.Replace(approvalDone, "orders", "inventory", 1), 200, 1, 1},
		{"wrong queue", approvalWorking, strings.Replace(approvalDone, "42", "43", 1), 200, 1, 1},
		{"partial", approvalWorking, `{"id":42,"database":"orders","executed":true}`, 200, 1, 1},
		{"unknown", approvalWorking, strings.Replace(approvalDone, "executed", "unknown", 1), 200, 1, 1},
		{"unavailable", approvalWorking, `{"error":"read unavailable"}`, 503, 1, 1},
		{"unauthorized", approvalWorking, `{"error":"access denied"}`, 403, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := approvalReplay(t, tc.accepted, tc.status, tc.final)
			srv := httptest.NewServer(f)
			defer srv.Close()
			code, out, errOut := runCLIAt(t, srv.URL, "", "approve", "42", "--yes")
			if code != tc.exit || strings.Contains(out, "approved and run") ||
				!strings.Contains(errOut, "/api/v1/changes/42?database=orders") {
				t.Fatalf("expected exit %d and instructions for the original change, got %d", tc.exit, code)
			}
			checkApprovalCount(t, f, tc.polls)
		})
	}
}

func TestCLIApprove_InterruptOnlyStopsReading(t *testing.T) {
	f := approvalReplay(t, approvalWorking, 200, approvalWorking)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.ServeHTTP(w, r)
		if r.URL.Path == "/api/v1/changes/42" {
			cancel()
		}
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	code := runCLI(ctx, []string{"approve", "42", "--yes"}, cliEnv{
		getenv: func(k string) string {
			if k == "SAGE_API_TOKEN" {
				return cliTestToken
			}
			return srv.URL
		},
		stdin: strings.NewReader(""), stdout: &out, stderr: &errOut})
	if code != 1 || !strings.Contains(errOut.String(), "/api/v1/changes/42?database=orders") {
		t.Fatalf("cancelled status check should leave a follow-up path, exit %d", code)
	}
	checkApprovalCount(t, f, 1)
}

func TestCLIApprove_ScheduledIsNotRunning(t *testing.T) {
	f := approvalReplay(t, approvalWorking, 200, approvalDone)
	f.on(t, "POST /api/v1/approvals/42/approve", 200,
		`{"status":"scheduled","executed":false,"run_after_label":"Thu 02:00 UTC"}`)
	srv := httptest.NewServer(f)
	defer srv.Close()
	code, out, errOut := runCLIAt(t, srv.URL, "", "approve", "42", "--yes")
	if code != 0 || !strings.Contains(out, "Thu 02:00 UTC") || strings.Contains(out, "Working") ||
		errOut != "" {
		t.Fatalf("expected the maintenance window, got exit %d", code)
	}
	checkApprovalCount(t, f, 0)
}

func TestCLIApprove_RedirectDoesNotResubmit(t *testing.T) {
	f := approvalReplay(t, approvalWorking, 200, approvalDone)
	var submissions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if submissions.Add(1) == 1 {
				http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
				return
			}
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	code, _, errOut := runCLIAt(t, srv.URL, "", "approve", "42", "--yes")
	if code != 1 || submissions.Load() != 1 ||
		!strings.Contains(errOut, "/api/v1/changes/42?database=orders") {
		t.Fatalf("redirect led to %d submissions, exit %d", submissions.Load(), code)
	}
}
