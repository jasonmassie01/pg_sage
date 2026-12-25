package main

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/mcptoken"
)

// The real CLI and router must agree on GET authorization, the accepted
// receipt and the terminal status. Release ANALYZE only after the first
// HTTP status check was answered, so no sleep must guess when to unblock.
func TestCLIDB_FollowDelayedApproval(t *testing.T) {
	d := newCLIDB(t)
	id := d.queue(t, "safe")
	token, _ := cliToken(t, d.pool, []string{mcptoken.ScopeRead, mcptoken.ScopeApprove})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	table := pgx.Identifier{"public", d.table}.Sanitize()
	if _, err := tx.Exec(ctx, "LOCK TABLE "+table+" IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	watch := &approvalProgressTransport{tx: tx}
	var out, errOut bytes.Buffer
	code := runCLI(ctx, []string{"approve", strconv.Itoa(id), "--yes", "--json"}, cliEnv{
		getenv: func(k string) string {
			switch k {
			case "SAGE_API_TOKEN":
				return token
			case "SAGE_API_URL":
				return d.url
			}
			return ""
		},
		client: &http.Client{Transport: watch}, stdin: strings.NewReader(""),
		stdout: &out, stderr: &errOut,
	})
	if code != 0 || watch.posts != 1 || watch.polls < 2 ||
		!strings.Contains(errOut.String(), "Working") {
		t.Fatalf("exit=%d posts=%d status reads=%d last HTTP=%d",
			code, watch.posts, watch.polls, watch.last)
	}
	b := assertOneJSONDocument(t, "delayed approval", out.String())
	if b["id"] != float64(id) || b["database"] != "orders" || b["status"] != "executed" ||
		b["executed"] != true || b["action_log_id"] == nil || d.executions(t) != 1 {
		t.Fatal("expected one completed action with a matching database and action log")
	}
}

type approvalProgressTransport struct {
	tx                 pgx.Tx
	posts, polls, last int
}

func (w *approvalProgressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost {
		w.posts++
	}
	response, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	w.last = response.StatusCode
	if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v1/changes/") {
		w.polls++
		if w.polls == 1 {
			if err := w.tx.Rollback(req.Context()); err != nil {
				_ = response.Body.Close()
				return nil, err
			}
		}
	}
	return response, nil
}
