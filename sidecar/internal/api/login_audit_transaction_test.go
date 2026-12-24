package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/auth"
)

// Hold an audit-table lock in another connection. The application must stop
// before the HTTP timeout, preserve the user's state and allow a clean retry.
func TestSignInAuditLockRecovery(t *testing.T) {
	freshLoginLimiters(t)
	f := newAuthzFixture(t, nil, nil)
	id, email := f.createUser(t, "audit", auth.RoleViewer)
	since := f.maxAuditID(t)
	SetClientIPResolver(func(*http.Request) string { return "192.0.2.43" })
	t.Cleanup(func() { SetClientIPResolver(nil) })
	blockedLogin(t, f, email, 0, 9*time.Second)
	blockedLogin(t, f, email, time.Second, 4*time.Second)
	var clean bool
	err := f.pool.QueryRow(t.Context(), `SELECT known_clients='[]' AND last_login IS NULL
 AND NOT EXISTS (SELECT 1 FROM sage.sessions WHERE user_id=$1)
 FROM sage.users WHERE id=$1 FOR UPDATE`, id).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("abandoned audit left login state, err=%v", err)
	}
	if len(f.auditSince(t, since, auth.AuditLoginFailed)) != 0 ||
		len(f.auditSince(t, since, auth.AuditLoginSucceeded)) != 0 {
		t.Fatal("a store error was recorded as a credential outcome")
	}
	if len(loginLimiter.attempts)+len(loginFailureBudget.attempts)+
		len(loginAddressBudget.attempts) != 0 {
		t.Fatal("a failed audit consumed a password attempt")
	}
	rec := submitFixtureLogin(f, email, fixturePassword, nil)
	if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 2 {
		t.Fatalf("sign-in after unlock = %d, want two cookies", rec.Code)
	}
	rows := f.auditSince(t, since, auth.AuditLoginSucceeded)
	if len(rows) != 1 || rows[0].SourceIP != "192.0.2.43" ||
		rows[0].Actor != id || rows[0].Target != id || rows[0].Detail["method"] != "password" {
		t.Fatalf("want one password sign-in with resolved client and user, got %d rows", len(rows))
	}
}

func blockedLogin(t *testing.T, f *linkFixture, email string, limit, ceiling time.Duration) {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), f.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(t.Context()); err != nil {
			t.Errorf("close audit locker: %v", err)
		}
	}()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// An old handler with no deadline must fail rather than hang the suite.
	if _, err = tx.Exec(t.Context(),
		"SET LOCAL idle_in_transaction_session_timeout = '15s'"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(t.Context(), "LOCK TABLE sage.auth_audit IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if limit != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(loginBody(email, fixturePassword)))
	rec := httptest.NewRecorder()
	start := time.Now()
	loginHandler(f.pool)(rec, req)
	took := time.Since(start)
	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatalf("release lock after %s: %v", took, err)
	}
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "own_store_away") ||
		rec.Header().Get("Retry-After") != "5" || len(rec.Result().Cookies()) != 0 ||
		took > ceiling || !strings.Contains(rec.Body.String(), "could not complete sign-in") {
		t.Fatalf("blocked audit returned %d after %s, want retryable 503 by %s",
			rec.Code, took, ceiling)
	}
}
