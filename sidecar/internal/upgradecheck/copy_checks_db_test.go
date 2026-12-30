package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Every fixture uses template0 in a disposable test database. The shared
// defaults read must see only that database, even while another one exists.
func TestReadCopyChecksLive(t *testing.T) {
	d := newDB(t, "")
	if d.major < 14 || d.major > 18 {
		tx, _ := currentCatalog(t, d)
		got, err := ReadCopyChecks(d.ctx, tx, d.major)
		if err == nil || len(got) != 0 || !strings.Contains(err.Error(), "18") {
			t.Fatalf("PG%d source returned %d checks and %v", d.major, len(got), err)
		}
		return
	}
	t.Run("Siblings", func(t *testing.T) { checkCopySiblings(t, d) })
	t.Run("Snapshot", func(t *testing.T) { checkCopySnapshot(t, d) })
	t.Run("Savepoints", checkCopySavepoints)
	t.Run("Limits", checkCopyLimits)
	t.Run("TemporaryRoutines", checkCopyTemporaryRoutines)
	t.Run("Interruptions", checkCopyInterruptions)
}

// Use a different fixture session to change the database-only default
// after the caller has established its snapshot. Only a fresh read sees it.
func checkCopySnapshot(t *testing.T, writer liveDB) {
	d := newDB(t, "")
	db := pgx.Identifier{d.name}.Sanitize()
	tx, _ := currentCatalog(t, d)
	writer.exec(t, Tag+"ALTER DATABASE "+db+" SET standard_conforming_strings = off")
	got, err := ReadCopyChecks(d.ctx, tx, d.major)
	requireCopyEvidence(t, got, err, [4]int{})
	next, _ := currentCatalog(t, d)
	got, err = ReadCopyChecks(d.ctx, next, d.major)
	requireCopyEvidence(t, got, err, [4]int{1, 0, 0, 0})
	requireCopySetting(t, got[0], "database", d.name, stringMode)
}

// A negative expected count indicates one failed catalog read.
func requireCopyEvidence(t *testing.T, got []Check, err error, counts [4]int) {
	t.Helper()
	ids := []string{"database_defaults", "routine_settings", "casts", "network_keys"}
	if err != nil || len(got) != len(ids) {
		t.Fatalf("wanted four independent checks, got %d and %v", len(got), err)
	}
	for i, c := range got {
		n, status, state := counts[i], Pass, ""
		switch {
		case n < 0:
			n, status, state = 0, Unknown, "42P01"
		case n > 0:
			status = Block
		}
		if c.ID != ids[i] || c.Title == "" || c.Reason == "" || c.Status != status ||
			c.Total != n || c.Rows == nil || len(c.Rows) != min(n, 50) ||
			c.Incomplete != (status == Unknown) || c.SQLState != state {
			t.Fatalf("expected %s %s with %d hits, got %+v", ids[i], status, n, c)
		}
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{`"setting":`, `"value":`, "copy_hidden",
		"fixture_missing_upgrade_relation", "SELECT 42"} {
		if strings.Contains(string(data), hidden) {
			t.Errorf("unexpected %q in evidence", hidden)
		}
	}
}

func checkCopySiblings(t *testing.T, first liveDB) {
	second := newDB(t, "")
	first.exec(t, Tag+toUUID, Tag+`CREATE FUNCTION public.local_only(integer)
		RETURNS int LANGUAGE sql SET standard_conforming_strings=yes AS 'SELECT 42'`)
	db := pgx.Identifier{second.name}.Sanitize()
	second.exec(t, Tag+"ALTER DATABASE "+db+" SET escape_string_warning = on",
		Tag+"ALTER DATABASE "+db+" SET application_name = 'copy_hidden'",
		Tag+`CREATE SCHEMA "Odd.Name"`,
		Tag+`CREATE FUNCTION "Odd.Name"."Sub ""Case"(integer) RETURNS int LANGUAGE sql
			SET standard_conforming_strings = off SET application_name = 'copy_hidden'
			AS 'SELECT 42'`,
		Tag+`CREATE FUNCTION "Odd.Name"."Sub ""Case"(text) RETURNS int LANGUAGE sql
			SET standard_conforming_strings = on AS 'SELECT 42'`,
		Tag+`CREATE PROCEDURE public.copy_proc() LANGUAGE sql
			SET escape_string_warning = on AS 'SELECT 42'`)
	a, _ := currentCatalog(t, first)
	b, _ := currentCatalog(t, second)
	type result struct {
		checks []Check
		err    error
	}
	ch := make(chan result, 1)
	go func() {
		got, err := ReadCopyChecks(first.ctx, a, first.major)
		ch <- result{got, err}
	}()
	got, err := ReadCopyChecks(second.ctx, b, second.major)
	other := <-ch
	requireCopyEvidence(t, other.checks, other.err, [4]int{0, 0, 1, 0})
	requireCopyEvidence(t, got, err, [4]int{1, 2, 0, 0})
	cast := other.checks[2].Rows[0]
	if cast["object"] != "bytea to uuid" || cast["kind"] != "cast" {
		t.Fatalf("wrong direction in first database: %v", cast)
	}
	requireCopySetting(t, got[0], "database", second.name, "escape_string_warning")
	requireCopySetting(t, got[1], "routine", `"Odd.Name"."Sub ""Case"(integer)`, stringMode)
	requireCopySetting(t, got[1], "routine", "public.copy_proc()", "escape_string_warning")
}

func requireCopySetting(t *testing.T, c Check, source, object, name string) {
	t.Helper()
	for _, r := range c.Rows {
		if len(r) == 4 && r["name"] == name && r["source"] == source &&
			r["object"] == object && r["change"] != "" {
			return
		}
	}
	t.Errorf("missing exact %s %s override on %s: %+v", source, name, object, c.Rows)
}

func checkCopySavepoints(t *testing.T) {
	d := newDB(t, "")
	db := pgx.Identifier{d.name}.Sanitize()
	d.exec(t, Tag+"ALTER DATABASE "+db+" SET standard_conforming_strings = off",
		Tag+`CREATE FUNCTION public.f() RETURNS int LANGUAGE sql
			SET escape_string_warning = off AS 'SELECT 42'`,
		Tag+toBytes, Tag+"CREATE EXTENSION btree_gist", Tag+"CREATE TABLE routes(a inet, b cidr)",
		Tag+`CREATE INDEX "Bad ix" ON routes USING gist(a gist_inet_ops, b gist_cidr_ops)`,
		Tag+"CREATE INDEX native_ix ON routes USING gist(a pg_catalog.inet_ops)")
	tx, _ := currentCatalog(t, d)
	all := [4]int{1, 1, 1, 1}
	before, err := ReadCopyChecks(d.ctx, tx, d.major)
	requireCopyEvidence(t, before, err, all)
	key := before[3].Rows[0]
	if key["object"] != `public."Bad ix"` || key["kind"] != "btree_gist" ||
		before[2].Rows[0]["object"] != "uuid to bytea" {
		t.Fatalf("lost precise object identity: %+v", before[2:])
	}
	for i, relation := range []string{"pg_catalog.pg_db_role_setting", "pg_catalog.pg_proc",
		"pg_catalog.pg_cast", "pg_catalog.pg_opclass"} {
		want := all
		want[i] = -1
		got, err := ReadCopyChecks(d.ctx, missingCatalog{tx, relation}, d.major)
		requireCopyEvidence(t, got, err, want)
		for j := range before {
			if i != j && !reflect.DeepEqual(before[j], got[j]) {
				t.Errorf("failed %s altered independent %s", relation, got[j].ID)
			}
		}
	}
	again, err := ReadCopyChecks(d.ctx, tx, d.major)
	if err != nil || !reflect.DeepEqual(before, again) {
		t.Fatalf("calling snapshot lost after failed catalog reads: %v %+v", err, again)
	}
	checkCopyInterrupted(t, d, tx, before)
}

// Interrupt the third savepoint. The first two checks use the real live
// snapshot. Cancellation timing does not depend on server speed.
type copyStopTx struct {
	pgx.Tx
	attempts int
	cancel   context.CancelFunc
}

func (s *copyStopTx) Begin(ctx context.Context) (pgx.Tx, error) {
	s.attempts++
	if s.attempts != 3 {
		return s.Tx.Begin(ctx)
	}
	if s.cancel != nil {
		s.cancel()
		return nil, context.Canceled
	}
	return nil, &pgconn.PgError{Code: "57014", Message: "fixture_diagnostic"}
}

func checkCopyInterrupted(t *testing.T, d liveDB, tx pgx.Tx, before []Check) {
	t.Helper()
	ctx, cancel := context.WithCancel(d.ctx)
	defer cancel()
	stop := &copyStopTx{Tx: tx, cancel: cancel}
	got, err := ReadCopyChecks(ctx, stop, d.major)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, before[:2]) ||
		stop.attempts != 3 {
		t.Errorf("cancellation lost completed evidence or continued: %+v %v", got, err)
	}
	stop = &copyStopTx{Tx: tx}
	got, err = ReadCopyChecks(d.ctx, stop, d.major)
	if sqlState(err) != "57014" || len(got) != 3 || !reflect.DeepEqual(got[:2], before[:2]) ||
		got[2].ID != "casts" || got[2].Status != Unknown || stop.attempts != 3 {
		t.Errorf("server timeout lost completed evidence or continued: %+v %v", got, err)
	}
}

func checkCopyLimits(t *testing.T) {
	for _, n := range []int{0, 1, 50, 51} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			d := newDB(t, "")
			d.exec(t, Tag+"CREATE EXTENSION btree_gist", Tag+"CREATE TABLE routes(a inet)",
				Tag+"CREATE INDEX native_ix ON routes USING gist(a pg_catalog.inet_ops)")
			if n == 1 {
				d.exec(t, Tag+`CREATE FUNCTION sample_01() RETURNS int LANGUAGE sql
					SET escape_string_warning = on AS 'SELECT 42'`,
					Tag+"CREATE INDEX sample_01 ON routes USING gist(a)")
			}
			if n >= 50 {
				d.exec(t, Tag+`DO $$
					BEGIN
					  FOR j IN 1..50 LOOP
					    EXECUTE format('CREATE FUNCTION %I() RETURNS int LANGUAGE sql
					      SET escape_string_warning = on AS ''SELECT 42''', 'sample_' || j);
					    EXECUTE format('CREATE INDEX %I ON routes USING gist(a)', 'sample_' || j);
					  END LOOP;
					END $$`)
			}
			if n == 51 {
				d.exec(t, Tag+`CREATE FUNCTION sample_51() RETURNS int LANGUAGE sql
					SET standard_conforming_strings = off AS 'SELECT 42'`,
					Tag+"CREATE INDEX sample_51 ON routes USING gist(a)")
			}
			tx, _ := currentCatalog(t, d)
			got, err := ReadCopyChecks(d.ctx, tx, d.major)
			requireCopyEvidence(t, got, err, [4]int{0, n, 0, n})
			if n == 51 {
				requireCopySetting(t, got[1], "routine", "public.sample_51()", stringMode)
				if !slices.ContainsFunc(got[1].Rows, func(r Row) bool {
					return r["name"] == "escape_string_warning"
				}) {
					t.Error("the cap erased the common setting")
				}
			}
		})
	}
}
