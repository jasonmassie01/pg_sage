package upgradecheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

func checkCopyTemporaryRoutines(t *testing.T) {
	d := newDB(t, "")
	owner, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Release()
	for _, sql := range []string{
		Tag + "CREATE TEMP TABLE context_for_temp_schema(i int)",
		Tag + `CREATE FUNCTION pg_temp.f() RETURNS int LANGUAGE sql
		     SET escape_string_warning = on AS 'SELECT 42'`,
	} {
		if _, err := owner.Exec(d.ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var oid uint32
	err = owner.QueryRow(d.ctx, Tag+"SELECT pg_catalog.pg_my_temp_schema()").Scan(&oid)
	if err != nil || oid == 0 {
		t.Fatalf("missing fixture namespace: %d, %v", oid, err)
	}
	t.Run("OnlyTemporary", func(t *testing.T) {
		requireCopyRoutines(t, d, owner, oid)
	})
	d.exec(t, Tag+`CREATE FUNCTION public.f() RETURNS int LANGUAGE sql
		SET escape_string_warning = on AS 'SELECT 42'`)
	t.Run("SameName", func(t *testing.T) {
		requireCopyRoutines(t, d, owner, oid, "public.f()")
	})
	d.exec(t, Tag+`CREATE SCHEMA "PG_temp_42"`, Tag+"CREATE SCHEMA pgxtemp_4",
		Tag+`CREATE FUNCTION "PG_temp_42".f() RETURNS int LANGUAGE sql
			SET escape_string_warning = on AS 'SELECT 42'`,
		Tag+`CREATE FUNCTION pgxtemp_4.pg_temp_7() RETURNS int LANGUAGE sql
			SET escape_string_warning = on AS 'SELECT 42'`)
	t.Run("PermanentNames", func(t *testing.T) {
		requireCopyRoutines(t, d, owner, oid,
			"public.f()", `"PG_temp_42".f()`, "pgxtemp_4.pg_temp_7()")
	})
}

func requireCopyRoutines(t *testing.T, d liveDB, owner catalogread.Beginner,
	oid uint32, want ...string) {
	t.Helper()
	other, _ := currentCatalog(t, d)
	var visible int
	err := other.QueryRow(d.ctx, Tag+`SELECT count(*) FROM pg_catalog.pg_proc
		WHERE pronamespace = $1 AND proname = 'f' AND proconfig IS NOT NULL`, oid).Scan(&visible)
	if err != nil || visible != 1 {
		t.Fatalf("other session cannot see temporary routine: %d, %v", visible, err)
	}
	own, err := catalogread.BeginSnapshot(d.ctx, owner, Tag, DefaultStatementTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := own.Rollback(d.ctx); err != nil {
			t.Errorf("close owner snapshot: %v", err)
		}
	}()
	for _, tx := range []pgx.Tx{other, own} {
		var count int
		// The ordinary U6 path must share the fix with the copy reader.
		const query = Tag + "SELECT count(*) FROM (" + routineSettingsSQL + ") AS u6"
		err := tx.QueryRow(d.ctx, query, MaxRows, []string{"escape_string_warning"}).Scan(&count)
		if err != nil || count != len(want) {
			t.Errorf("U6 got %d stored routines, want %d, %v", count, len(want), err)
		}
		got, err := ReadCopyChecks(d.ctx, tx, d.major)
		requireCopyEvidence(t, got, err, [4]int{0, len(want), 0, 0})
		for _, name := range want {
			requireCopySetting(t, got[1], "routine", name, "escape_string_warning")
		}
	}
}

// Inject a loss just before a savepoint or cancel after a real successful
// release. Earlier reads retain the live snapshot and actual catalog rows.
type copyInterruptTx struct {
	pgx.Tx
	stop, attempts int
	failure        error
	cancel         context.CancelFunc
}

func (s *copyInterruptTx) Begin(ctx context.Context) (pgx.Tx, error) {
	s.attempts++
	if s.attempts != s.stop {
		return s.Tx.Begin(ctx)
	}
	if s.failure != nil {
		return nil, fmt.Errorf("fixture_diagnostic: %w", s.failure)
	}
	sp, err := s.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return copyCancelOnRelease{sp, s.cancel}, nil
}

type copyCancelOnRelease struct {
	pgx.Tx
	cancel context.CancelFunc
}

func (s copyCancelOnRelease) Commit(ctx context.Context) error {
	if err := s.Tx.Commit(ctx); err != nil {
		return err
	}
	s.cancel()
	return nil
}

func checkCopyInterruptions(t *testing.T) {
	d := newDB(t, "")
	db := pgx.Identifier{d.name}.Sanitize()
	d.exec(t, Tag+"ALTER DATABASE "+db+" SET escape_string_warning = on",
		Tag+`CREATE FUNCTION public.f() RETURNS int LANGUAGE sql
			SET standard_conforming_strings = off AS 'SELECT 42'`,
		Tag+toBytes, Tag+toUUID)
	tx, _ := currentCatalog(t, d)
	before, err := ReadCopyChecks(d.ctx, tx, d.major)
	requireCopyEvidence(t, before, err, [4]int{1, 1, 2, 0})
	for _, stop := range []int{1, 2, 3} {
		ctx, cancel := context.WithCancel(d.ctx)
		cut := &copyInterruptTx{Tx: tx, stop: stop, cancel: cancel}
		got, err := ReadCopyChecks(ctx, cut, d.major)
		cancel()
		if !errors.Is(err, context.Canceled) || cut.attempts != stop ||
			!reflect.DeepEqual(got, before[:stop]) {
			t.Errorf("completed check %d lost at cancellation: %+v, %v", stop, got, err)
		}
	}
	for _, state := range []string{"08006", "57P01", "57P02", "57P03", "57P04",
		"57P05", "25P02", "25P03", "25P04", "40001"} {
		pg := &pgconn.PgError{Code: state, Message: "fixture_diagnostic"}
		requireCopyLoss(t, d, tx, before, pg)
	}
	for _, cause := range []error{pgx.ErrTxClosed, io.EOF, io.ErrUnexpectedEOF,
		net.ErrClosed, context.Canceled, context.DeadlineExceeded} {
		requireCopyLoss(t, d, tx, before, cause)
	}
	t.Run("ServerErrors", func(t *testing.T) {
		checkCopyServerErrors(t, d, tx, before)
	})
	finished, err := catalogread.BeginSnapshot(d.ctx, d.pool, Tag, DefaultStatementTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if err := finished.Rollback(d.ctx); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCopyChecks(d.ctx, finished, d.major)
	if !errors.Is(err, pgx.ErrTxClosed) || len(got) > 1 {
		t.Fatalf("closed transaction returned %d checks and %v", len(got), err)
	}
}

// A nonfatal statement error on the last read is a gap. A fatal response
// there still needs a scan error because no subsequent read tests the session.
func checkCopyServerErrors(t *testing.T, d liveDB, tx pgx.Tx, before []Check) {
	for _, tc := range []struct {
		stop                  int
		code, display, stable string
		interrupt             bool
	}{
		{3, "72000", "ERROR", "ERROR", true},
		{4, "53200", "ERREUR FATALE", "FATAL", true},
		{4, "53200", "PANIQUE", "PANIC", true},
		{4, "53200", "FATAL", "", true},
		{4, "53200", "ERREUR", "ERROR", false},
	} {
		pg := &pgconn.PgError{Code: tc.code, Severity: tc.display,
			SeverityUnlocalized: tc.stable, Message: "fixture_diagnostic"}
		cut := &copyInterruptTx{Tx: tx, stop: tc.stop, failure: pg}
		got, err := ReadCopyChecks(d.ctx, cut, d.major)
		if cut.attempts != tc.stop || len(got) != tc.stop ||
			!reflect.DeepEqual(got[:tc.stop-1], before[:tc.stop-1]) {
			t.Errorf("%s %s: got %d reads, %d checks or lost prior blockers",
				tc.code, tc.display, cut.attempts, len(got))
			continue
		}
		last := got[tc.stop-1]
		if last.ID != before[tc.stop-1].ID || last.Status != Unknown || !last.Incomplete ||
			last.Total != 0 || len(last.Rows) != 0 || last.SQLState != tc.code ||
			strings.Contains(last.Reason, "fixture_diagnostic") {
			t.Errorf("%s %s: unexpected failed check %+v", tc.code, tc.display, last)
		}
		if (err != nil) != tc.interrupt || err != nil &&
			(sqlState(err) != tc.code || strings.Contains(err.Error(), "fixture_diagnostic")) {
			t.Errorf("%s %s: want interruption %t, got %v", tc.code, tc.display, tc.interrupt, err)
		}
	}
}

func requireCopyLoss(t *testing.T, d liveDB, tx pgx.Tx, before []Check, cause error) {
	t.Helper()
	cut := &copyInterruptTx{Tx: tx, stop: 3, failure: cause}
	got, err := ReadCopyChecks(d.ctx, cut, d.major)
	state := sqlState(cause)
	if err == nil || cut.attempts != 3 || len(got) < 2 || len(got) > 3 ||
		!reflect.DeepEqual(got[:2], before[:2]) || strings.Contains(err.Error(), "fixture_diagnostic") {
		t.Errorf("lost snapshot (%v) returned %d reads and %d checks, %v",
			cause, cut.attempts, len(got), err)
		return
	}
	if state != "" && sqlState(err) != state || state == "" && !errors.Is(err, cause) {
		t.Errorf("lost interruption classification for %v: %v", cause, err)
	}
	if len(got) == 3 && (got[2].ID != "casts" || got[2].Status != Unknown ||
		!got[2].Incomplete || got[2].Total != 0 || got[2].SQLState != state ||
		len(got[2].Rows) != 0 || strings.Contains(got[2].Reason, "fixture_diagnostic")) {
		t.Errorf("untrustworthy interrupted check: %+v", got[2])
	}
}
