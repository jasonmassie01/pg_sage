package schema

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The manager serializes bootstrap. The concurrent cursor and replacement
// races use the actual API against fresh PostgreSQL in the api package.
func TestInboxSeenScopeMigration(t *testing.T) {
	last := pinnedMigration(t, 208, "ddlInboxDatabaseSeen")
	if last.name != "ddlInboxDatabaseSeen" || !strings.Contains(last.sql, "SET LOCAL lock_timeout") ||
		!strings.Contains(last.sql, "CREATE TABLE IF NOT EXISTS sage.inbox_database_seen") {
		t.Fatal("missing dedicated, bounded visit migration")
	}
	for _, statement := range classifyStep(last.sql) {
		if statement.shape == shapeUnknown {
			t.Fatalf("unclassified visit DDL %s", statement.sql)
		}
	}
	pool := freshSchemaPool(t, "inboxscoped")
	ctx := t.Context()
	for i := range 2 {
		if err := Bootstrap(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := pool.Exec(ctx, `WITH u AS (
				INSERT INTO sage.users(email,password) VALUES('t@example.invalid','x') RETURNING id)
				INSERT INTO sage.inbox_database_seen(user_id,database_id,identity_hash,seen_at)
				SELECT id,NULL,decode(repeat('11',32),'hex'),now() FROM u`); err != nil {
				t.Fatal(err)
			}
		}
	}
	var intact bool
	err := pool.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(u.inbox_seen_at IS NULL
		AND v.database_id IS NULL AND v.seen_at IS NOT NULL AND isfinite(v.seen_at))
		FROM sage.inbox_database_seen v JOIN sage.users u ON v.user_id=u.id`).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("visit retention or global isolation %v, %v", intact, err)
	}
	checkInvalidVisit(t, pool)
}

func checkInvalidVisit(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, bad := range []string{
		"UPDATE sage.inbox_database_seen SET seen_at='infinity'",
		"UPDATE sage.inbox_database_seen SET identity_hash='x'",
		"UPDATE sage.inbox_database_seen SET database_id=-1",
		"UPDATE sage.inbox_database_seen SET database_id=0",
		`INSERT INTO sage.inbox_database_seen(user_id,database_id,identity_hash,seen_at)
			SELECT user_id,NULL,identity_hash,seen_at FROM sage.inbox_database_seen`,
	} {
		if _, err := pool.Exec(t.Context(), bad); err == nil {
			t.Fatalf("visit constraints accepted %s", bad)
		}
	}
}
