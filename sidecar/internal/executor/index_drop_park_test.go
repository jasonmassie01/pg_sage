package executor

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// No concurrent access tests here: these functions are stateless.

func TestParkedDropSQL(t *testing.T) {
	p := parkedIndex{OID: 4294967295, Schema: `we"ird`, Name: "Idx B"}
	want := `"we""ird"."pg_sage_drop_4294967295"`
	for approved, got := range map[string]string{
		`DROP INDEX CONCURRENTLY "s"."i";`:         "DROP INDEX CONCURRENTLY " + want,
		"drop\n index\tconcurrently if exists s.i": "DROP INDEX CONCURRENTLY " + want,
		`DROP INDEX "s"."concurrently";`:           "DROP INDEX " + want,
		"DROP INDEX s.i":                           "DROP INDEX " + want,
		"":                                         "DROP INDEX " + want,
	} {
		if sql := p.dropSQL(approved); sql != got {
			t.Errorf("dropSQL(%q) = %q, want %q", approved, sql, got)
		}
	}
	if n := len(p.name()); n > 63 {
		t.Errorf("the parked name has %d bytes, PostgreSQL would cut it", n)
	}
}

func TestParkRenameError(t *testing.T) {
	d := &indexDrop{drop: indexFacts{Schema: "public", Name: "idx_b", OID: 7}}
	for code, want := range map[string]string{
		"42P01": "content_changed", "42501": "missing_privilege"} {
		err := d.renameError(&pgconn.PgError{Code: code, Message: "raw"})
		var refusal *IndexDropRefusal
		if !errors.As(err, &refusal) || refusal.Code() != want {
			t.Errorf("%s = %v, want the refusal %s", code, err, want)
		}
	}
	if err := d.renameError(&pgconn.PgError{Code: "55P03"}); !errors.Is(err,
		ErrLockNotAvailable) || errors.Is(err, ErrIndexDropRefused) {
		t.Errorf("lock timeout = %v, want a retryable lock error", err)
	}
	if err := d.renameError(errors.New("connection reset")); err == nil ||
		errors.Is(err, ErrIndexDropRefused) {
		t.Errorf("lost connection = %v, want the plain failure", err)
	}
}

func TestUnparkWithoutAPark(t *testing.T) {
	cause := errors.New("refused before the rename")
	var none *indexDrop
	if err := none.unpark(t.Context(), cause); err != cause {
		t.Errorf("nil drop = %v, want the error as it is", err)
	}
	if err := (&indexDrop{}).unpark(t.Context(), cause); err != cause {
		t.Errorf("unparked drop = %v, want the error as it is", err)
	}
	if err := (&indexDrop{parked: true}).unpark(t.Context(), nil); err != nil {
		t.Errorf("finished drop = %v, want nothing to restore", err)
	}
}
