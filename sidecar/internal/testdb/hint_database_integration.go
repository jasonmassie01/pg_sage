//go:build integration

package testdb

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewHintDatabase owns a fresh disposable database. Never repurpose a
// caller's schema. Use the installed extension whenever it supports query IDs.
func NewHintDatabase(t testing.TB) *pgxpool.Pool {
	t.Helper()
	db, err := pgxpool.New(t.Context(), CreateDatabase(t, "hint_contract"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var version string
	var exists, compatible bool
	err = db.QueryRow(t.Context(), `SELECT
 COALESCE((SELECT extversion FROM pg_extension WHERE extname='pg_hint_plan'),'absent'),
 to_regclass('hint_plan.hints') IS NOT NULL,
 EXISTS(SELECT FROM pg_attribute WHERE attrelid=to_regclass('hint_plan.hints')
 AND attname='query_id' AND NOT attisdropped)`).Scan(&version, &exists, &compatible)
	if err != nil {
		t.Fatalf("inspect hint layout: %v", err)
	}
	if compatible {
		t.Logf("testing installed pg_hint_plan %s query_id table", version)
		return db
	}
	t.Logf("pg_hint_plan %s, SQL contract only with a private query_id table", version)
	if exists {
		// Leave the older extension's columns and indexes intact in this fixture.
		if _, err := db.Exec(t.Context(), "ALTER TABLE hint_plan.hints RENAME TO hints_legacy"); err != nil {
			t.Fatal(err)
		}
	}
	_, err = db.Exec(t.Context(), `CREATE SCHEMA IF NOT EXISTS hint_plan;
 CREATE TABLE hint_plan.hints(query_id bigint NOT NULL,application_name text NOT NULL,
 hints text NOT NULL, CONSTRAINT fixture_query_app UNIQUE(query_id,application_name))`)
	if err != nil {
		t.Fatalf("create query_id fixture: %v", err)
	}
	return db
}
