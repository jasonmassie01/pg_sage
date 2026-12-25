package auth

import (
	"errors"
	"testing"
)

func TestLocalAdminRecoveryIsAuditedAndLimited(t *testing.T) {
	pool, ctx := setupOIDCPool(t), t.Context()
	viewer := passwordUser(t, pool, "viewer@example.com")
	if _, err := ResetLocalAdmin(ctx, pool, "viewer@example.com"); err == nil {
		t.Fatal("viewer reset through recovery command")
	}
	if !CheckPassword(storedHash(t, pool, viewer), pwOld) {
		t.Fatal("viewer password changed")
	}
	id, err := CreateUser(ctx, pool, "owner@example.com", pwOld, RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateUser(ctx, pool, "other@example.com", pwOld, RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := ResetLocalAdmin(ctx, pool, ""); !errors.Is(err, ErrChooseLocalAdmin) {
		t.Fatalf("ambiguous destination: %v", err)
	}
	session, err := CreateSession(ctx, pool, id)
	if err != nil {
		t.Fatal(err)
	}
	temp, err := ResetLocalAdmin(ctx, pool, "OWNER@example.com")
	if err != nil || temp == "" {
		t.Fatalf("local recovery: %v", err)
	}
	if _, err := ValidateSession(ctx, pool, session); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("old session accepted: %v", err)
	}
	u, err := Authenticate(ctx, pool, "owner@example.com", temp)
	if err != nil || u.ID != id || !u.MustChangePassword {
		t.Fatalf("new login: %v", err)
	}
	var count int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM sage.auth_audit WHERE event='password_reset'
 AND target_user_id=$1 AND detail->>'source'='local_cli'`, id).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("missing audit: %d, %v", count, err)
	}
}
