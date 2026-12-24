//go:build integration

package auth

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestPreparedUserValidatesBeforeWriteAndChecksAvailabilityAtInsert(t *testing.T) {
	pool := setupTestPool(t)
	ctx := t.Context()
	secret := strings.Repeat("界", 24)
	insert, err := PrepareUser("  New@Example.com ", secret, RoleViewer)
	if err != nil || insert == nil {
		t.Fatalf("prepare 72-byte password: %v", err)
	}
	var count int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM sage.users").Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("preparation inserted %d rows: %v", count, err)
	}
	id, err := insert(ctx, pool)
	if err != nil || id < 1 {
		t.Fatalf("insert id=%d: %v", id, err)
	}
	var email, role, hash string
	var change bool
	err = pool.QueryRow(ctx, `SELECT email, role, password, must_change_password
    FROM sage.users WHERE id=$1`, id).Scan(&email, &role, &hash, &change)
	if err != nil || email != "new@example.com" || role != RoleViewer || change {
		t.Fatalf("unexpected persisted account for id=%d: %v", id, err)
	}
	cost, err := bcrypt.Cost([]byte(hash))
	if err != nil || cost != BcryptCost || !CheckPassword(hash, secret) {
		t.Fatal("prepared account failed production bcrypt cost or password check")
	}
	if next, err := insert(ctx, pool); next != 0 || !errors.Is(err, ErrEmailInUse) {
		t.Fatalf("repeated insertion id=%d error=%v, want ErrEmailInUse", next, err)
	}
}
