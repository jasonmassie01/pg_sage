package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
)

// The account read succeeds, but the store cannot commit a session. The
// read-only connection pool leaves the shared test database writable.
func TestSignInStoreRecovery(t *testing.T) {
	freshLoginLimiters(t)
	f := newAuthzFixture(t, nil, nil)
	id, email := f.createUser(t, "restored", auth.RoleViewer)
	since := f.maxAuditID(t)
	cfg := f.pool.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	unavailable, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unavailable.Close)
	outage := &linkFixture{surfaceFixture: &surfaceFixture{pool: unavailable}}
	for i := 0; i < 5; i++ {
		rec := submitFixtureLogin(outage, email, fixturePassword, nil)
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), "own_store_away") ||
			!strings.Contains(rec.Body.String(), "could not complete sign-in") ||
			rec.Header().Get("Retry-After") != "5" || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("read-only account store attempt %d = %d, want retryable 503", i+1, rec.Code)
		}
	}
	if len(loginLimiter.attempts) != 0 || len(loginFailureBudget.attempts) != 0 ||
		len(loginAddressBudget.attempts) != 0 {
		t.Fatal("a failed write consumed a password attempt")
	}
	if len(f.auditSince(t, since, auth.AuditLoginFailed)) != 0 ||
		len(f.auditSince(t, since, auth.AuditLoginSucceeded)) != 0 {
		t.Fatal("unavailable sign-in was audited as an authentication outcome")
	}
	var clean bool
	err = f.pool.QueryRow(t.Context(), `SELECT known_clients='[]' AND last_login IS NULL
 AND NOT EXISTS (SELECT 1 FROM sage.sessions WHERE user_id=$1)
 FROM sage.users WHERE id=$1`, id).Scan(&clean)
	if err != nil || !clean {
		t.Fatal("failed login partly committed")
	}
	start := time.Now()
	rec := submitFixtureLogin(f, email, fixturePassword, nil)
	if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 2 ||
		time.Since(start) > 5*time.Second {
		t.Fatalf("login after store recovery = %d after %s", rec.Code, time.Since(start))
	}
}
